package events_processor

import (
	"context"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/getlago/lago/events-processor/config/kafka"
	"github.com/getlago/lago/events-processor/models"
	"github.com/getlago/lago/events-processor/processors/pipeline"
	"github.com/getlago/lago/events-processor/utils"
)

type EventProcessor struct {
	EnrichmentService        *EventEnrichmentService
	ProducerService          *EventProducerService
	RefreshService           *SubscriptionRefreshService
	AttributionValuesService *AttributionValuesService
}

func NewEventProcessor(enrichmentService *EventEnrichmentService, producerService *EventProducerService, refreshService *SubscriptionRefreshService, attributionValuesService *AttributionValuesService) *EventProcessor {
	return &EventProcessor{
		EnrichmentService:        enrichmentService,
		ProducerService:          producerService,
		RefreshService:           refreshService,
		AttributionValuesService: attributionValuesService,
	}
}

// NewBatch prepares the records of one poll. A record failing with a retryable error is
// retried until it is older than maxRetryAge.
func (processor *EventProcessor) NewBatch(records []*kgo.Record, maxRetryAge time.Duration) kafka.RecordBatch {
	return pipeline.NewBatch(
		records,
		"PostProcess.ProcessEvents",
		func(ctx context.Context, event *models.Event, progress *pipeline.Progress) utils.AnyResult {
			return processor.processEvent(ctx, event, progress)
		},
		processor.ProducerService.ProduceToDeadLetterQueue,
		maxRetryAge,
	)
}

// processEvent runs the lookups before producing anything, so that a failed lookup leaves nothing
// to undo. The enriched event is then produced before the messages that make the API compute usage
// including it. progress skips the steps an earlier attempt of the record already went through.
func (processor *EventProcessor) processEvent(ctx context.Context, event *models.Event, progress *pipeline.Progress) utils.Result[*models.EnrichedEvent] {
	enrichedEvent, produced := progress.Enriched().(*models.EnrichedEvent)
	if !produced {
		enrichedEventResult := processor.EnrichmentService.EnrichEvent(event)
		if enrichedEventResult.Failure() {
			return failedResult(enrichedEventResult, enrichedEventResult.ErrorCode(), enrichedEventResult.ErrorMessage())
		}
		enrichedEvent = enrichedEventResult.Value()
	}

	notifiesAPI := enrichedEvent.Subscription != nil && event.NotAPIPostProcessed()

	if notifiesAPI && !progress.Done(pipeline.StepChargedInAdvance) {
		payInAdvanceResult := processor.EnrichmentService.HasPayInAdvanceCharge(enrichedEvent)
		if payInAdvanceResult.Failure() {
			return failedResult(payInAdvanceResult, "fetch_pay_in_advance_charge", "Error fetching pay in advance charge")
		}

		if !payInAdvanceResult.Value() {
			progress.Mark(pipeline.StepChargedInAdvance)
		}
	}

	err := progress.Run(pipeline.StepEnriched, func() error {
		if err := processor.ProducerService.ProduceEnrichedEvent(ctx, enrichedEvent); err != nil {
			return err
		}
		progress.KeepEnriched(enrichedEvent)

		// Reporting values must never delay the event, so it runs in the background.
		go processor.AttributionValuesService.ReportAttributionValues(ctx, enrichedEvent)
		return nil
	})
	if err != nil {
		return pipeline.ProduceFailedResult[*models.EnrichedEvent](err, "produce_enriched_event", "Error producing enriched event")
	}

	if !notifiesAPI {
		return utils.SuccessResult(enrichedEvent)
	}

	inAdvanceErr := progress.Run(pipeline.StepChargedInAdvance, func() error {
		return processor.ProducerService.ProduceChargedInAdvanceEvent(ctx, enrichedEvent)
	})

	// The enriched event is produced, so its usage is flagged even when its charged in advance
	// event is not. A failed flag is returned first, so the record is retried with its push.
	if !progress.Done(pipeline.StepFlagged) {
		flagResult := processor.RefreshService.FlagSubscriptionRefresh(ctx, enrichedEvent)
		if flagResult.Failure() {
			return failedResult(flagResult, "flag_subscription_refresh", "Error flagging subscription refresh")
		}
		progress.Mark(pipeline.StepFlagged)
	}

	if inAdvanceErr != nil {
		return pipeline.ProduceFailedResult[*models.EnrichedEvent](inAdvanceErr, "produce_charged_in_advance_event", "Error producing charged in advance event")
	}

	return utils.SuccessResult(enrichedEvent)
}

func failedResult(r utils.AnyResult, code string, message string) utils.Result[*models.EnrichedEvent] {
	return pipeline.FailedResult[*models.EnrichedEvent](r, code, message)
}
