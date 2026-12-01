package pipeline

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"golang.org/x/sync/errgroup"

	"github.com/getlago/lago/events-processor/config/kafka"
	"github.com/getlago/lago/events-processor/config/tracing"
	"github.com/getlago/lago/events-processor/utils"
)

// Batch processes the records of one poll, in as many rounds as the consumer runs.
// E is the raw event a pipeline decodes each record into.
type Batch[E any, P interface {
	*E
	IngestedTime() time.Time
}] struct {
	spanName    string
	process     func(context.Context, P, *Progress) utils.AnyResult
	deadLetter  func(context.Context, E, utils.AnyResult)
	maxRetryAge time.Duration
	pending     []*pendingRecord[E]
}

type pendingRecord[E any] struct {
	record   *kgo.Record
	event    E
	progress Progress
	failure  utils.AnyResult
	reported *failureKind
}

// failureKind tells apart the failures of a record that are reported separately.
type failureKind struct {
	code      string
	retryable bool
}

// NewBatch decodes the records. A record that fails with a retryable error stays pending, with
// the steps it already went through, until it succeeds or is older than maxRetryAge: then it goes
// to the dead letter queue. A maxRetryAge of 0 sends it there at once.
func NewBatch[E any, P interface {
	*E
	IngestedTime() time.Time
}](
	records []*kgo.Record,
	spanName string,
	process func(context.Context, P, *Progress) utils.AnyResult,
	deadLetter func(context.Context, E, utils.AnyResult),
	maxRetryAge time.Duration,
) *Batch[E, P] {
	batch := &Batch[E, P]{
		spanName:    spanName,
		process:     process,
		deadLetter:  deadLetter,
		maxRetryAge: maxRetryAge,
		pending:     make([]*pendingRecord[E], 0, len(records)),
	}

	for _, record := range records {
		pending := &pendingRecord[E]{record: record}
		if err := json.Unmarshal(record.Value, &pending.event); err != nil {
			// Unmarshalling would fail forever, so the record is committed without processing.
			slog.Error("Error unmarshalling message", slog.String("error", err.Error()))
			utils.CaptureError(err)
			continue
		}

		batch.pending = append(batch.pending, pending)
	}

	return batch
}

// Process runs the pending records concurrently and returns those left to retry.
func (b *Batch[E, P]) Process(ctx context.Context) kafka.PendingRecords {
	span := tracing.StartSpan(ctx, b.spanName)
	defer span.End()

	span.SetAttribute("records.length", len(b.pending))

	g := errgroup.Group{}

	var mu sync.Mutex
	retries := make([]*pendingRecord[E], 0)

	for _, pending := range b.pending {
		g.Go(func() error {
			sp := tracing.StartSpan(ctx, "PostProcess.ProcessOneEvent")
			defer sp.End()

			if b.processOne(ctx, pending) {
				return nil
			}

			mu.Lock()
			retries = append(retries, pending)
			mu.Unlock()
			return nil
		})
	}

	_ = g.Wait()

	slices.SortFunc(retries, func(a, b *pendingRecord[E]) int {
		return cmp.Compare(a.record.Offset, b.record.Offset)
	})
	b.pending = retries

	return b.summary()
}

// processOne returns false when the record must be retried.
func (b *Batch[E, P]) processOne(ctx context.Context, pending *pendingRecord[E]) bool {
	event := P(&pending.event)

	result := b.process(ctx, event, &pending.progress)
	if result.Success() {
		return true
	}

	// A record is reported on its first failure, then only when it fails another way.
	kind := failureKind{code: result.ErrorCode(), retryable: result.IsRetryable()}
	if pending.reported == nil || *pending.reported != kind {
		pending.reported = &kind
		reportFailure(result, pending.event)
	}

	if result.IsRetryable() && time.Since(event.IngestedTime()) < b.maxRetryAge {
		pending.failure = result
		// Enrichment writes into the event, such as a custom expression's result in its
		// properties, so the next round starts again from the record.
		// The record was decoded once already, so it decodes again.
		pending.event = *new(E)
		_ = json.Unmarshal(pending.record.Value, &pending.event)
		return false
	}

	b.deadLetter(ctx, pending.event, result)
	return true
}

func reportFailure(result utils.AnyResult, event any) {
	slog.Error(
		result.ErrorMessage(),
		slog.String("error_code", result.ErrorCode()),
		slog.String("error", result.ErrorMsg()),
	)

	if result.IsCapturable() {
		utils.CaptureErrorResultWithExtra(result, "event", event)
	}
}

func (b *Batch[E, P]) summary() kafka.PendingRecords {
	summary := kafka.PendingRecords{Count: len(b.pending)}
	if summary.Count == 0 {
		return summary
	}

	summary.FirstOffset = b.pending[0].record.Offset
	summary.LastOffset = b.pending[len(b.pending)-1].record.Offset
	summary.Err = b.pending[0].failure.Error()

	for _, pending := range b.pending {
		code := pending.failure.ErrorCode()
		if !slices.Contains(summary.ErrorCodes, code) {
			summary.ErrorCodes = append(summary.ErrorCodes, code)
		}
	}

	return summary
}
