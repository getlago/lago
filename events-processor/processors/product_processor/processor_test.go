package product_processor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/getlago/lago/events-processor/models"
	"github.com/getlago/lago/events-processor/processors/pipeline"
)

func TestProcessEvent(t *testing.T) {
	for _, mode := range testModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Run("writes the enriched event", func(t *testing.T) {
				env := setupTestEnv(t, mode.useCache)
				defer env.Cleanup()

				event := buildEvent()
				env.DataStore.SetBillableMetric(buildBillableMetric())

				result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

				require.True(t, result.Success())
				assert.Equal(t, 1, env.Producers.enriched.ExecutionCount)
				assert.Equal(t, 0, env.Producers.deadLetter.ExecutionCount)
			})

			t.Run("does not produce anything when enrichment fails", func(t *testing.T) {
				env := setupTestEnv(t, mode.useCache)
				defer env.Cleanup()

				env.DataStore.ExpectBillableMetricNotFound()

				event := buildEvent()
				result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

				assert.False(t, result.Success())
				assert.Equal(t, "fetch_billable_metric", result.ErrorCode())
				assert.Equal(t, 0, env.Producers.enriched.ExecutionCount)
			})
		})
	}
}

func TestProcessEventChargedInAdvance(t *testing.T) {
	for _, mode := range testModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Run("produces the event when the contract has an advance rate card for the metric", func(t *testing.T) {
				env := setupTestEnvChargingInAdvance(t, mode.useCache)
				defer env.Cleanup()

				env.DataStore.SetBillableMetric(buildBillableMetric())
				env.DataStore.ExpectAdvanceRateCard(true)

				event := buildEvent()
				result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

				require.True(t, result.Success())
				assert.Equal(t, 1, env.Producers.enriched.ExecutionCount)
				assert.Equal(t, 1, env.Producers.inAdvance.ExecutionCount)
				assert.Equal(t, []byte(orgID+"-tx_1"), env.Producers.inAdvance.Key)
			})

			t.Run("does not produce the event when no rate card of the contract is billed in advance", func(t *testing.T) {
				env := setupTestEnvChargingInAdvance(t, mode.useCache)
				defer env.Cleanup()

				env.DataStore.SetBillableMetric(buildBillableMetric())
				env.DataStore.ExpectAdvanceRateCard(false)

				event := buildEvent()
				result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

				require.True(t, result.Success())
				assert.Equal(t, 1, env.Producers.enriched.ExecutionCount)
				assert.Equal(t, 0, env.Producers.inAdvance.ExecutionCount)
			})

			t.Run("does not look the rate cards up for an event the API already post processed", func(t *testing.T) {
				env := setupTestEnvChargingInAdvance(t, mode.useCache)
				defer env.Cleanup()

				env.DataStore.SetBillableMetric(buildBillableMetric())

				event := buildEvent()
				event.Source = models.HTTP_RUBY
				event.SourceMetadata = &models.SourceMetadata{ApiPostProcess: true}
				result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

				// No lookup was expected: an unexpected query would fail the result.
				require.True(t, result.Success())
				assert.Equal(t, 1, env.Producers.enriched.ExecutionCount)
				assert.Equal(t, 0, env.Producers.inAdvance.ExecutionCount)
			})

			t.Run("does not look the rate cards up without the in advance topic", func(t *testing.T) {
				env := setupTestEnv(t, mode.useCache)
				defer env.Cleanup()

				env.DataStore.SetBillableMetric(buildBillableMetric())

				event := buildEvent()
				result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

				require.True(t, result.Success())
				assert.Equal(t, 1, env.Producers.enriched.ExecutionCount)
				assert.Equal(t, 0, env.Producers.inAdvance.ExecutionCount)
			})

			t.Run("fails when the rate cards can't be looked up", func(t *testing.T) {
				env := setupTestEnvChargingInAdvance(t, mode.useCache)
				defer env.Cleanup()

				env.DataStore.SetBillableMetric(buildBillableMetric())
				env.DataStore.ExpectAdvanceRateCardError()

				event := buildEvent()
				result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

				// Nothing is produced, so a failed lookup leaves nothing to undo.
				assert.False(t, result.Success())
				assert.Equal(t, "fetch_advance_rate_card", result.ErrorCode())
				assert.Equal(t, 0, env.Producers.enriched.ExecutionCount)
				assert.Equal(t, 0, env.Producers.inAdvance.ExecutionCount)
			})
		})
	}
}

func TestProcessEventProduceFailures(t *testing.T) {
	for _, mode := range testModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Run("stops when the enriched event is not produced", func(t *testing.T) {
				env := setupTestEnvChargingInAdvance(t, mode.useCache)
				defer env.Cleanup()

				env.DataStore.SetBillableMetric(buildBillableMetric())
				env.DataStore.ExpectAdvanceRateCard(true)
				env.Producers.enriched.Fail = true

				event := buildEvent()
				result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

				assert.False(t, result.Success())
				assert.False(t, result.IsRetryable())
				assert.Equal(t, "produce_enriched_event", result.ErrorCode())
				assert.Equal(t, 0, env.Producers.inAdvance.ExecutionCount)
				assert.Equal(t, 0, env.Producers.deadLetter.ExecutionCount)
			})

			t.Run("reports the charged in advance event that is not produced", func(t *testing.T) {
				env := setupTestEnvChargingInAdvance(t, mode.useCache)
				defer env.Cleanup()

				env.DataStore.SetBillableMetric(buildBillableMetric())
				env.DataStore.ExpectAdvanceRateCard(true)
				env.Producers.inAdvance.Fail = true

				event := buildEvent()
				result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

				assert.False(t, result.Success())
				assert.False(t, result.IsRetryable())
				assert.Equal(t, "produce_charged_in_advance_event", result.ErrorCode())
				assert.Equal(t, 1, env.Producers.enriched.ExecutionCount)
			})
		})
	}
}

func TestProcessEventContractRefresh(t *testing.T) {
	for _, mode := range testModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Run("flags the contract of an event sent straight to Kafka", func(t *testing.T) {
				env := setupTestEnv(t, mode.useCache)
				defer env.Cleanup()

				env.DataStore.SetBillableMetric(buildBillableMetric())

				event := buildEvent()
				result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

				require.True(t, result.Success())
				assert.Equal(t, 1, env.Producers.enriched.ExecutionCount)

				// The contract is flagged from a goroutine, so that it never delays the event.
				assert.Eventually(t, func() bool {
					return env.FlagStore.Executions() == 1
				}, time.Second, 10*time.Millisecond)
				assert.Equal(t, orgID+":contract_ext_id", env.FlagStore.Key)
			})

			t.Run("flags the contract of an API event the API does not post process", func(t *testing.T) {
				metadatas := []struct {
					name     string
					metadata *models.SourceMetadata
				}{
					{"without metadata", nil},
					{"without the post processing", &models.SourceMetadata{ApiPostProcess: false}},
				}

				for _, metadata := range metadatas {
					t.Run(metadata.name, func(t *testing.T) {
						env := setupTestEnv(t, mode.useCache)
						defer env.Cleanup()

						env.DataStore.SetBillableMetric(buildBillableMetric())

						event := buildEvent()
						event.Source = models.HTTP_RUBY
						event.SourceMetadata = metadata.metadata
						result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

						require.True(t, result.Success())
						assert.Eventually(t, func() bool {
							return env.FlagStore.Executions() == 1
						}, time.Second, 10*time.Millisecond)
						assert.Equal(t, orgID+":contract_ext_id", env.FlagStore.Key)
					})
				}
			})

			t.Run("does not flag the contract of an event the API already post processed", func(t *testing.T) {
				env := setupTestEnv(t, mode.useCache)
				defer env.Cleanup()

				env.DataStore.SetBillableMetric(buildBillableMetric())

				event := buildEvent()
				event.Source = models.HTTP_RUBY
				event.SourceMetadata = &models.SourceMetadata{ApiPostProcess: true}
				result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

				// The API tracks the contract of the events it post processes itself.
				require.True(t, result.Success())
				assert.Equal(t, 1, env.Producers.enriched.ExecutionCount)

				time.Sleep(50 * time.Millisecond)
				assert.Equal(t, 0, env.FlagStore.Executions())
			})

			t.Run("writes the event and succeeds when the flag fails", func(t *testing.T) {
				env := setupTestEnvChargingInAdvance(t, mode.useCache)
				defer env.Cleanup()

				env.DataStore.SetBillableMetric(buildBillableMetric())
				env.DataStore.ExpectAdvanceRateCard(true)
				env.FlagStore.ReturnedError = errors.New("connection refused")

				event := buildEvent()
				result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

				// The record is not retried for its flag.
				require.True(t, result.Success())
				assert.Equal(t, 1, env.Producers.enriched.ExecutionCount)
				assert.Equal(t, 1, env.Producers.inAdvance.ExecutionCount)
				assert.Equal(t, 0, env.Producers.deadLetter.ExecutionCount)
				assert.Eventually(t, func() bool {
					return env.FlagStore.Executions() == 1
				}, time.Second, 10*time.Millisecond)
			})

			t.Run("writes the event without a flag store", func(t *testing.T) {
				env := setupTestEnvWithoutFlagStore(t, mode.useCache)
				defer env.Cleanup()

				env.DataStore.SetBillableMetric(buildBillableMetric())

				event := buildEvent()
				result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

				require.True(t, result.Success())
				assert.Equal(t, 1, env.Producers.enriched.ExecutionCount)
				assert.Equal(t, 0, env.Producers.deadLetter.ExecutionCount)
			})

			t.Run("does not flag the contract when the rate cards can't be looked up", func(t *testing.T) {
				env := setupTestEnvChargingInAdvance(t, mode.useCache)
				defer env.Cleanup()

				env.DataStore.SetBillableMetric(buildBillableMetric())
				env.DataStore.ExpectAdvanceRateCardError()

				event := buildEvent()
				result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

				// The contract is flagged only once its event is produced.
				assert.False(t, result.Success())
				assert.Equal(t, "fetch_advance_rate_card", result.ErrorCode())
				assert.Equal(t, 0, env.Producers.enriched.ExecutionCount)

				time.Sleep(50 * time.Millisecond)
				assert.Equal(t, 0, env.FlagStore.Executions())
			})

			t.Run("does not flag the contract when the enriched event is not produced", func(t *testing.T) {
				env := setupTestEnv(t, mode.useCache)
				defer env.Cleanup()

				env.DataStore.SetBillableMetric(buildBillableMetric())
				env.Producers.enriched.Fail = true

				event := buildEvent()
				result := env.Processor.processEvent(context.Background(), &event, &pipeline.Progress{})

				assert.False(t, result.Success())
				assert.Equal(t, "produce_enriched_event", result.ErrorCode())

				time.Sleep(50 * time.Millisecond)
				assert.Equal(t, 0, env.FlagStore.Executions())
			})

			t.Run("flags the contract once when the record is processed again", func(t *testing.T) {
				env := setupTestEnvChargingInAdvance(t, mode.useCache)
				defer env.Cleanup()

				progress := &pipeline.Progress{}
				event := buildEvent()

				env.DataStore.SetBillableMetric(buildBillableMetric())
				env.DataStore.ExpectAdvanceRateCard(true)
				env.Producers.inAdvance.Fail = true

				result := env.Processor.processEvent(context.Background(), &event, progress)
				require.False(t, result.Success())
				assert.Eventually(t, func() bool {
					return env.FlagStore.Executions() == 1
				}, time.Second, 10*time.Millisecond)

				// Only the charged in advance event is produced again: the contract was
				// flagged with the enriched event.
				env.DataStore.ExpectAdvanceRateCard(true)
				env.Producers.inAdvance.Fail = false

				result = env.Processor.processEvent(context.Background(), &event, progress)

				require.True(t, result.Success())
				assert.Equal(t, 1, env.Producers.enriched.ExecutionCount)

				time.Sleep(50 * time.Millisecond)
				assert.Equal(t, 1, env.FlagStore.Executions())
			})
		})
	}
}

func TestProcessEventAgain(t *testing.T) {
	for _, mode := range testModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Run("produces only the charged in advance event when it failed", func(t *testing.T) {
				env := setupTestEnvChargingInAdvance(t, mode.useCache)
				defer env.Cleanup()

				progress := &pipeline.Progress{}
				event := buildEvent()

				env.DataStore.SetBillableMetric(buildBillableMetric())
				env.DataStore.ExpectAdvanceRateCard(true)
				env.Producers.inAdvance.Fail = true

				result := env.Processor.processEvent(context.Background(), &event, progress)
				require.False(t, result.Success())

				// The enriched event is reused: only the rate card is looked up again.
				env.DataStore.ExpectAdvanceRateCard(true)
				env.Producers.inAdvance.Fail = false

				result = env.Processor.processEvent(context.Background(), &event, progress)

				require.True(t, result.Success())
				assert.Equal(t, 1, env.Producers.enriched.ExecutionCount)
				assert.Equal(t, 2, env.Producers.inAdvance.ExecutionCount)
			})

			t.Run("does not look the rate cards up again once none was billed in advance", func(t *testing.T) {
				env := setupTestEnvChargingInAdvance(t, mode.useCache)
				defer env.Cleanup()

				progress := &pipeline.Progress{}
				event := buildEvent()

				env.DataStore.SetBillableMetric(buildBillableMetric())
				env.DataStore.ExpectAdvanceRateCard(false)
				env.Producers.enriched.Fail = true

				result := env.Processor.processEvent(context.Background(), &event, progress)
				require.False(t, result.Success())

				// No rate card lookup is expected: an unexpected query would fail the result.
				env.DataStore.SetBillableMetric(buildBillableMetric())
				env.Producers.enriched.Fail = false

				result = env.Processor.processEvent(context.Background(), &event, progress)

				require.True(t, result.Success())
				assert.Equal(t, 2, env.Producers.enriched.ExecutionCount)
				assert.Equal(t, 0, env.Producers.inAdvance.ExecutionCount)
			})
		})
	}
}

func TestProcessEventsWhenTheEnrichedEventIsNotProduced(t *testing.T) {
	env := setupTestEnv(t, true)
	defer env.Cleanup()

	env.DataStore.SetBillableMetric(buildBillableMetric())
	env.Producers.enriched.Fail = true

	records := []*kgo.Record{eventRecord(t, 1, buildEvent())}
	pending := env.Processor.NewBatch(records, time.Hour).Process(context.Background())

	// The record goes to the dead letter queue once, and is not retried.
	assert.Equal(t, 0, pending.Count)
	assert.Equal(t, 1, env.Producers.deadLetter.ExecutionCount)
}

func TestProcessEvents(t *testing.T) {
	env := setupTestEnv(t, true)
	defer env.Cleanup()

	env.DataStore.SetBillableMetric(buildBillableMetric())

	valid := buildEvent()
	withoutContract := valid
	withoutContract.ExternalContractID = ""
	withoutContract.TransactionID = "tx_2"

	records := []*kgo.Record{
		eventRecord(t, 1, valid),
		eventRecord(t, 2, withoutContract),
		{Value: []byte("not json"), Offset: 3},
	}

	pending := env.Processor.NewBatch(records, time.Hour).Process(context.Background())

	// No record is left to retry: the valid one is enriched, the one without a
	// contract id goes to the dead letter queue although it was just ingested
	// (it is not retried), and unparsable JSON is skipped.
	assert.Equal(t, 0, pending.Count)
	assert.Equal(t, 1, env.Producers.enriched.ExecutionCount)
	assert.Equal(t, 1, env.Producers.deadLetter.ExecutionCount)
}
