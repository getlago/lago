package product_processor

import (
	"context"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/getlago/lago/events-processor/config/kafka"
	"github.com/getlago/lago/events-processor/models"
	"github.com/getlago/lago/events-processor/processors/pipeline"
	"github.com/getlago/lago/events-processor/utils"
)

// ProductProcessor consumes the product raw events topic, where product catalog
// organizations send their events keyed by external_contract_id.
type ProductProcessor struct {
	EnrichmentService *EnrichmentService
	ProducerService   *ProducerService
	RefreshService    *ContractRefreshService
}

func NewProductProcessor(enrichmentService *EnrichmentService, producerService *ProducerService, refreshService *ContractRefreshService) *ProductProcessor {
	return &ProductProcessor{
		EnrichmentService: enrichmentService,
		ProducerService:   producerService,
		RefreshService:    refreshService,
	}
}

// NewBatch prepares the records of one poll. A record failing with a retryable error is
// retried until it is older than maxRetryAge.
func (processor *ProductProcessor) NewBatch(records []*kgo.Record, maxRetryAge time.Duration) kafka.RecordBatch {
	return pipeline.NewBatch(
		records,
		"ProductProcess.ProcessEvents",
		func(ctx context.Context, event *models.ProductEvent, progress *pipeline.Progress) utils.AnyResult {
			return processor.processEvent(ctx, event, progress)
		},
		processor.ProducerService.ProduceToDeadLetterQueue,
		maxRetryAge,
	)
}

// processEvent writes the enriched event, and also sends it to the in advance topic
// when its contract bills the metric in advance. The API then picks the rate card.
// Once the enriched event is produced, it flags the contract, so that the API
// evaluates its alerts.
// progress skips the steps an earlier attempt of the record already went through.
func (processor *ProductProcessor) processEvent(ctx context.Context, event *models.ProductEvent, progress *pipeline.Progress) utils.Result[*models.ProductEnrichedEvent] {
	enrichedEvent, produced := progress.Enriched().(*models.ProductEnrichedEvent)
	if !produced {
		enrichedEventResult := processor.EnrichmentService.EnrichEvent(event)
		if enrichedEventResult.Failure() {
			return enrichedEventResult
		}
		enrichedEvent = enrichedEventResult.Value()
	}

	// Looked up before anything is produced, so that a failed lookup leaves nothing to undo.
	chargedInAdvance := false
	if processor.ProducerService.ChargesInAdvance() && event.NotAPIPostProcessed() && !progress.Done(pipeline.StepChargedInAdvance) {
		advanceResult := processor.EnrichmentService.HasAdvanceRateCard(enrichedEvent)
		if advanceResult.Failure() {
			return pipeline.FailedResult[*models.ProductEnrichedEvent](advanceResult, "fetch_advance_rate_card", "Error fetching advance rate card")
		}
		chargedInAdvance = advanceResult.Value()
		if !chargedInAdvance {
			progress.Mark(pipeline.StepChargedInAdvance)
		}
	}

	err := progress.Run(pipeline.StepEnriched, func() error {
		if err := processor.ProducerService.ProduceEnrichedEvent(ctx, enrichedEvent); err != nil {
			return err
		}
		progress.KeepEnriched(enrichedEvent)

		// The API tracks the contract of the events it post processes itself. A failed
		// flag does not fail the event, which is already produced: the next event of
		// the contract flags it again.
		if event.NotAPIPostProcessed() {
			flagResult := processor.RefreshService.FlagContractRefresh(ctx, enrichedEvent)
			if flagResult.Failure() {
				slog.Error(
					"Error flagging contract refresh",
					slog.String("organization_id", enrichedEvent.OrganizationID),
					slog.String("external_contract_id", enrichedEvent.ExternalContractID),
					slog.String("error", flagResult.ErrorMsg()),
				)
				utils.CaptureError(flagResult.Error())
			}
		}
		return nil
	})
	if err != nil {
		return pipeline.ProduceFailedResult[*models.ProductEnrichedEvent](err, "produce_enriched_event", "Error producing enriched event")
	}

	if !chargedInAdvance {
		return utils.SuccessResult(enrichedEvent)
	}

	err = progress.Run(pipeline.StepChargedInAdvance, func() error {
		return processor.ProducerService.ProduceChargedInAdvanceEvent(ctx, enrichedEvent)
	})
	if err != nil {
		return pipeline.ProduceFailedResult[*models.ProductEnrichedEvent](err, "produce_charged_in_advance_event", "Error producing charged in advance event")
	}

	return utils.SuccessResult(enrichedEvent)
}
