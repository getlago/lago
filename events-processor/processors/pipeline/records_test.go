package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/getlago/lago/events-processor/utils"
)

type testEvent struct {
	ID         string            `json:"id"`
	IngestedAt time.Time         `json:"ingested_at"`
	Properties map[string]string `json:"properties"`
}

func (e *testEvent) IngestedTime() time.Time {
	return e.IngestedAt
}

type testPipeline struct {
	mu          sync.Mutex
	results     map[string][]utils.Result[bool]
	calls       map[string]int
	deadLetters []string
}

func newTestPipeline(results map[string][]utils.Result[bool]) *testPipeline {
	return &testPipeline{results: results, calls: make(map[string]int)}
}

// process returns the scripted results of the event in turn, and marks a step done on success.
func (p *testPipeline) process(_ context.Context, event *testEvent, progress *Progress) utils.AnyResult {
	p.mu.Lock()
	defer p.mu.Unlock()

	call := p.calls[event.ID]
	p.calls[event.ID]++

	results := p.results[event.ID]
	if call >= len(results) {
		progress.Mark(StepEnriched)
		return utils.SuccessResult(true)
	}

	return results[call]
}

func (p *testPipeline) deadLetter(_ context.Context, event testEvent, _ utils.AnyResult) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.deadLetters = append(p.deadLetters, event.ID)
}

func record(t *testing.T, offset int64, id string, ingestedAt time.Time) *kgo.Record {
	data, err := json.Marshal(testEvent{ID: id, IngestedAt: ingestedAt})
	require.NoError(t, err)

	return &kgo.Record{Value: data, Offset: offset}
}

func retryable(code string) utils.Result[bool] {
	return utils.FailedBoolResult(errors.New("connection refused")).AddErrorDetails(code, "Error")
}

func TestBatchProcess(t *testing.T) {
	now := time.Now()

	t.Run("keeps the records failing with a retryable error pending", func(t *testing.T) {
		p := newTestPipeline(map[string][]utils.Result[bool]{
			"b": {retryable("fetch_subscription")},
			"c": {retryable("flag_subscription_refresh"), retryable("flag_subscription_refresh")},
		})
		records := []*kgo.Record{record(t, 1, "a", now), record(t, 2, "b", now), record(t, 3, "c", now)}
		batch := NewBatch(records, "test", p.process, p.deadLetter, time.Hour)

		pending := batch.Process(context.Background())

		assert.Equal(t, 2, pending.Count)
		assert.Equal(t, int64(2), pending.FirstOffset)
		assert.Equal(t, int64(3), pending.LastOffset)
		assert.ElementsMatch(t, []string{"fetch_subscription", "flag_subscription_refresh"}, pending.ErrorCodes)
		assert.EqualError(t, pending.Err, "connection refused")

		pending = batch.Process(context.Background())

		assert.Equal(t, 1, pending.Count)
		assert.Equal(t, int64(3), pending.FirstOffset)

		pending = batch.Process(context.Background())

		assert.Equal(t, 0, pending.Count)
		assert.Equal(t, map[string]int{"a": 1, "b": 2, "c": 3}, p.calls)
		assert.Empty(t, p.deadLetters)
	})

	t.Run("keeps the progress of a record across rounds", func(t *testing.T) {
		var seen []bool
		process := func(_ context.Context, _ *testEvent, progress *Progress) utils.AnyResult {
			seen = append(seen, progress.Done(StepEnriched))
			if len(seen) == 1 {
				progress.Mark(StepEnriched)
				return retryable("flag_subscription_refresh")
			}
			return utils.SuccessResult(true)
		}
		p := newTestPipeline(nil)
		batch := NewBatch([]*kgo.Record{record(t, 1, "a", now)}, "test", process, p.deadLetter, time.Hour)

		batch.Process(context.Background())
		batch.Process(context.Background())

		assert.Equal(t, []bool{false, true}, seen)
	})

	t.Run("starts each round again from the record", func(t *testing.T) {
		var seen []string
		process := func(_ context.Context, event *testEvent, _ *Progress) utils.AnyResult {
			seen = append(seen, event.Properties["value"])
			// As a custom expression does, enrichment writes its result into the properties.
			event.Properties["value"] = event.Properties["value"] + "0"
			if len(seen) == 1 {
				return retryable("fetch_pay_in_advance_charge")
			}
			return utils.SuccessResult(true)
		}
		p := newTestPipeline(nil)
		data, err := json.Marshal(testEvent{ID: "a", IngestedAt: now, Properties: map[string]string{"value": "3"}})
		require.NoError(t, err)
		batch := NewBatch([]*kgo.Record{{Value: data, Offset: 1}}, "test", process, p.deadLetter, time.Hour)

		batch.Process(context.Background())
		batch.Process(context.Background())

		assert.Equal(t, []string{"3", "3"}, seen)
	})

	t.Run("sends a record older than the retry limit to the dead letter queue", func(t *testing.T) {
		p := newTestPipeline(map[string][]utils.Result[bool]{"a": {retryable("fetch_subscription")}})
		records := []*kgo.Record{record(t, 1, "a", now.Add(-2*time.Hour))}

		pending := NewBatch(records, "test", p.process, p.deadLetter, time.Hour).Process(context.Background())

		assert.Equal(t, 0, pending.Count)
		assert.Equal(t, []string{"a"}, p.deadLetters)
	})

	t.Run("sends a retryable failure to the dead letter queue at once without a retry limit", func(t *testing.T) {
		p := newTestPipeline(map[string][]utils.Result[bool]{"a": {retryable("fetch_subscription")}})

		pending := NewBatch([]*kgo.Record{record(t, 1, "a", now)}, "test", p.process, p.deadLetter, 0).Process(context.Background())

		assert.Equal(t, 0, pending.Count)
		assert.Equal(t, []string{"a"}, p.deadLetters)
	})

	t.Run("sends a non retryable failure to the dead letter queue", func(t *testing.T) {
		failure := utils.FailedBoolResult(errors.New("not found")).NonRetryable()
		p := newTestPipeline(map[string][]utils.Result[bool]{"a": {failure}})

		pending := NewBatch([]*kgo.Record{record(t, 1, "a", now)}, "test", p.process, p.deadLetter, time.Hour).Process(context.Background())

		assert.Equal(t, 0, pending.Count)
		assert.Equal(t, []string{"a"}, p.deadLetters)
	})

	t.Run("skips a record that is not valid JSON", func(t *testing.T) {
		p := newTestPipeline(nil)
		records := []*kgo.Record{{Value: []byte("not json"), Offset: 1}, record(t, 2, "a", now)}

		pending := NewBatch(records, "test", p.process, p.deadLetter, time.Hour).Process(context.Background())

		assert.Equal(t, 0, pending.Count)
		assert.Equal(t, map[string]int{"a": 1}, p.calls)
		assert.Empty(t, p.deadLetters)
	})
}

// captureSentryEvents records the events sent to Sentry instead of sending them.
func captureSentryEvents(t *testing.T) func() []*sentry.Event {
	var mu sync.Mutex
	var events []*sentry.Event

	require.NoError(t, sentry.Init(sentry.ClientOptions{
		BeforeSend: func(event *sentry.Event, _ *sentry.EventHint) *sentry.Event {
			mu.Lock()
			defer mu.Unlock()

			events = append(events, event)
			return nil
		},
	}))
	t.Cleanup(func() { _ = sentry.Init(sentry.ClientOptions{}) })

	return func() []*sentry.Event {
		mu.Lock()
		defer mu.Unlock()

		return append([]*sentry.Event(nil), events...)
	}
}

func TestBatchProcessReportsFailures(t *testing.T) {
	now := time.Now()

	t.Run("reports a retried record once, with its event", func(t *testing.T) {
		events := captureSentryEvents(t)
		p := newTestPipeline(map[string][]utils.Result[bool]{
			"a": {retryable("fetch_subscription"), retryable("fetch_subscription")},
		})
		batch := NewBatch([]*kgo.Record{record(t, 1, "a", now)}, "test", p.process, p.deadLetter, time.Hour)

		for range 3 {
			batch.Process(context.Background())
		}

		require.Len(t, events(), 1)
		assert.Equal(t, "fetch_subscription", events()[0].Extra["error_code"])
		assert.Equal(t, "a", events()[0].Extra["event"].(testEvent).ID)
	})

	t.Run("reports a record again when it fails another way", func(t *testing.T) {
		events := captureSentryEvents(t)
		failure := utils.FailedBoolResult(errors.New("not found")).NonRetryable().AddErrorDetails("fetch_subscription", "Error")
		p := newTestPipeline(map[string][]utils.Result[bool]{
			"a": {retryable("fetch_subscription"), retryable("fetch_subscription"), failure},
		})
		batch := NewBatch([]*kgo.Record{record(t, 1, "a", now)}, "test", p.process, p.deadLetter, time.Hour)

		for range 3 {
			batch.Process(context.Background())
		}

		// The retryable failure is reported once, then the one that sends the record to the dead letter queue.
		require.Len(t, events(), 2)
		assert.Equal(t, "not found", events()[1].Exception[0].Value)
		assert.Equal(t, []string{"a"}, p.deadLetters)
	})
}
