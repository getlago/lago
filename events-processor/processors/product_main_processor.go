package processors

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/getlago/lago/events-processor/config/kafka"
	"github.com/getlago/lago/events-processor/models"
	"github.com/getlago/lago/events-processor/processors/product_processor"
	"github.com/getlago/lago/events-processor/utils"
)

// StartProcessingProductEvents runs the product events pipeline: it consumes the events
// of product catalog organizations and never touches the subscription pipeline's
// topics, tables or refresh flags.
func StartProcessingProductEvents(ctx context.Context, config *Config) {
	if os.Getenv(envLagoKafkaProductRawEventsTopic) == "" {
		utils.LogAndPanic(fmt.Errorf("%s variable is required", envLagoKafkaProductRawEventsTopic), "product raw events topic is missing")
	}

	initKafkaConfig(config.TracerProvider)

	enrichedProducer, err := initProducer(ctx, envLagoKafkaProductEnrichedEventsTopic)
	if err != nil {
		utils.LogAndPanic(err, "failed to initialize product enriched events producer")
	}

	// Its own topic, so that a failed event keeps its external_contract_id in
	// product_events_dead_letter instead of an empty events_dead_letter column.
	deadLetterQueue, err := initProducer(ctx, envLagoKafkaProductEventsDeadLetterTopic)
	if err != nil {
		utils.LogAndPanic(err, "failed to initialize product events dead letter queue producer")
	}

	// Optional: without the topic, nothing is charged in advance, so the processor can be
	// deployed before the topic exists.
	var inAdvanceProducer kafka.MessageProducer
	if os.Getenv(envLagoKafkaProductEventsChargedInAdvanceTopic) != "" {
		inAdvanceProducer, err = initProducer(ctx, envLagoKafkaProductEventsChargedInAdvanceTopic)
		if err != nil {
			utils.LogAndPanic(err, "failed to initialize product events charged in advance producer")
		}
	}

	// The memory cache holds no contract nor rate card: charging in advance reads
	// PostgreSQL even with the cache.
	var productApiStore *models.ApiStore
	if config.Cache == nil || inAdvanceProducer != nil {
		var closeDB func()
		productApiStore, closeDB = initApiStore()
		defer closeDB()
	}

	contractFlagStore, closeFlagStore := initContractFlagStore(ctx)
	defer closeFlagStore()

	productProcessor := product_processor.NewProductProcessor(
		product_processor.NewEnrichmentService(productApiStore, config.Cache),
		product_processor.NewProducerService(enrichedProducer, inAdvanceProducer, deadLetterQueue),
		product_processor.NewContractRefreshService(contractFlagStore),
	)

	maxAge := retryMaxAge()

	// The consumer group name includes the topic, so LAGO_KAFKA_CONSUMER_GROUP can
	// be shared with the subscription pipeline.
	cg, err := kafka.NewConsumerGroup(
		kafkaConfig,
		&kafka.ConsumerGroupConfig{
			Topic:         os.Getenv(envLagoKafkaProductRawEventsTopic),
			ConsumerGroup: os.Getenv(envLagoKafkaConsumerGroup),
			NewBatch: func(records []*kgo.Record) kafka.RecordBatch {
				return productProcessor.NewBatch(records, maxAge)
			},
		})
	if err != nil {
		utils.LogAndPanic(err, "Error starting the product event consumer")
	}

	slog.Info("Starting product event consumer")
	cg.Start(ctx)
	slog.Info("Product event processor stopped")
}

// initContractFlagStore opens the Redis store contracts are flagged into, and returns the
// function closing it. Without LAGO_REDIS_STORE_URL, it returns no store: the events of
// this pipeline then do not wake the alerts of their contract.
func initContractFlagStore(ctx context.Context) (models.Flagger, func()) {
	if os.Getenv(envLagoRedisStoreURL) == "" {
		return nil, func() {}
	}

	flagStore, err := newFlagStore("contract_refreshed_v1")
	if err != nil {
		slog.Error("Error creating the flag store, contract refresh disabled", slog.String("error", err.Error()))
		utils.CaptureError(err)
		return nil, func() {}
	}

	// The store is kept when Redis can't be reached: go-redis dials again on the next
	// flag, so a Redis outage during a deploy doesn't disable flagging until the next
	// restart. Until Redis is back, a failed flag doesn't fail its event.
	if err := flagStore.Ping(ctx); err != nil {
		slog.Error("Error connecting to the flag store", slog.String("error", err.Error()))
		utils.CaptureError(err)
	}

	return flagStore, func() { _ = flagStore.Close() }
}
