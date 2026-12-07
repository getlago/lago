package events_processor

import (
	"context"
	"fmt"

	"github.com/getlago/lago/events-processor/config/kafka"
	"github.com/getlago/lago/events-processor/models"
	"github.com/getlago/lago/events-processor/processors/pipeline"
	"github.com/getlago/lago/events-processor/utils"
)

type EventProducerService struct {
	enrichedProducer  kafka.MessageProducer
	inAdvanceProducer kafka.MessageProducer
	producer          pipeline.Producer[models.Event]
}

func NewEventProducerService(enrichedProducer, inAdvanceProducer, deadLetterProducer kafka.MessageProducer) *EventProducerService {
	return &EventProducerService{
		enrichedProducer:  enrichedProducer,
		inAdvanceProducer: inAdvanceProducer,
		producer:          pipeline.NewProducer[models.Event](deadLetterProducer),
	}
}

func (eps *EventProducerService) ProduceEnrichedEvent(context context.Context, event *models.EnrichedEvent) error {
	return eps.produceEvent(context, event, eps.enrichedProducer)
}

func (eps *EventProducerService) ProduceChargedInAdvanceEvent(context context.Context, event *models.EnrichedEvent) error {
	return eps.produceEvent(context, event, eps.inAdvanceProducer)
}

func (eps *EventProducerService) ProduceToDeadLetterQueue(context context.Context, event models.Event, errorResult utils.AnyResult) {
	eps.producer.ProduceToDeadLetterQueue(context, event, errorResult)
}

func (eps *EventProducerService) produceEvent(context context.Context, event *models.EnrichedEvent, producer kafka.MessageProducer) error {
	msgKey := fmt.Sprintf("%s-%s", event.OrganizationID, event.TransactionID)
	return eps.producer.Produce(context, event, msgKey, producer)
}
