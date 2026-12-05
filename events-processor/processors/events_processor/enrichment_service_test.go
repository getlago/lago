package events_processor

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/getlago/lago/events-processor/cache"
	"github.com/getlago/lago/events-processor/models"
	"github.com/getlago/lago/events-processor/tests"
	"github.com/getlago/lago/events-processor/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type enrichmentTestEnv struct {
	EventProcessor *EventEnrichmentService
	DataStore      DataStore
	Cleanup        func()
}

func setupEnrichmentTestEnv(t *testing.T, useCache bool) *enrichmentTestEnv {
	var memCache *cache.Cache
	var apiStore *models.ApiStore
	var dataStore DataStore
	var cleanup func()

	if useCache {
		ctx := context.Background()
		memCache, _ = cache.NewCache(cache.CacheConfig{
			Context: ctx,
		})
		dataStore = &CacheDataStore{cache: memCache, t: t}
		cleanup = func() { memCache.Close() }
	} else {
		mockedStore, deleteFunc := tests.SetupMockStore(t)
		apiStore = models.NewApiStore(mockedStore.DB)
		dataStore = &MockDataStore{mock: mockedStore, t: t}
		cleanup = deleteFunc
	}

	processor := &EventEnrichmentService{
		apiStore: apiStore,
		memCache: memCache,
	}

	return &enrichmentTestEnv{
		EventProcessor: processor,
		DataStore:      dataStore,
		Cleanup:        cleanup,
	}
}

func TestEnrichEvent(t *testing.T) {
	testModes := []struct {
		name     string
		useCache bool
	}{
		{"WithCache", true},
		{"WithoutCache", false},
	}

	for _, mode := range testModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Run("Without Billable Metric", func(t *testing.T) {
				testEnv := setupEnrichmentTestEnv(t, mode.useCache)
				defer testEnv.Cleanup()

				event := models.Event{
					OrganizationID:         "1a901a90-1a90-1a90-1a90-1a901a901a90",
					ExternalSubscriptionID: "sub_id",
					Code:                   "api_calls",
					Timestamp:              1741007009,
				}

				testEnv.DataStore.ExpectBillableMetricNotFound()
				result := testEnv.EventProcessor.EnrichEvent(&event)
				assert.False(t, result.Success())
				if mode.useCache {
					assert.Equal(t, "Key not found", result.ErrorMsg())
				} else {
					assert.Equal(t, "record not found", result.ErrorMsg())
				}
				assert.Equal(t, "fetch_billable_metric", result.ErrorCode())
				assert.Equal(t, "Error fetching billable metric", result.ErrorMessage())
			})

			t.Run("When timestamp is invalid", func(t *testing.T) {
				testEnv := setupEnrichmentTestEnv(t, mode.useCache)
				defer testEnv.Cleanup()

				event := models.Event{
					OrganizationID:         "1a901a90-1a90-1a90-1a90-1a901a901a90",
					ExternalSubscriptionID: "sub_id",
					Code:                   "api_calls",
					Timestamp:              "2025-03-06 12:00:00",
					Source:                 "SQS",
				}

				bm := &models.BillableMetric{
					ID:              "bm123",
					OrganizationID:  event.OrganizationID,
					Code:            event.Code,
					AggregationType: models.AggregationTypeWeightedSum,
					FieldName:       "api_requests",
					Expression:      "",
					CreatedAt:       utils.NowNullTime(),
					UpdatedAt:       utils.NowNullTime(),
				}
				testEnv.DataStore.SetBillableMetric(bm)

				enrichResult := testEnv.EventProcessor.EnrichEvent(&event)
				assert.False(t, enrichResult.Success())
				assert.Contains(t, enrichResult.ErrorMsg(), "unsupported timestamp \"2025-03-06 12:00:00\": not a Unix timestamp")
				assert.Contains(t, enrichResult.ErrorMsg(), "or RFC3339")
				assert.Equal(t, "build_enriched_event", enrichResult.ErrorCode())
				assert.Equal(t, "Error while converting event to enriched event", enrichResult.ErrorMessage())
			})

			t.Run("When expression failed to evaluate", func(t *testing.T) {
				testEnv := setupEnrichmentTestEnv(t, mode.useCache)
				defer testEnv.Cleanup()

				event := models.Event{
					OrganizationID:         "1a901a90-1a90-1a90-1a90-1a901a901a90",
					ExternalSubscriptionID: "sub_id",
					Code:                   "api_calls",
					Timestamp:              "1741007009.123",
					Source:                 "SQS",
				}

				bm := &models.BillableMetric{
					ID:              "bm123",
					OrganizationID:  event.OrganizationID,
					Code:            event.Code,
					AggregationType: models.AggregationTypeWeightedSum,
					FieldName:       "api_requests",
					Expression:      "round(event.properties.value)",
					CreatedAt:       utils.NowNullTime(),
					UpdatedAt:       utils.NowNullTime(),
				}
				testEnv.DataStore.SetBillableMetric(bm)

				enrichResult := testEnv.EventProcessor.EnrichEvent(&event)
				assert.False(t, enrichResult.Success())
				assert.Contains(t, enrichResult.ErrorMsg(), "failed to evaluate expr: round(event.properties.value)")
				assert.Equal(t, "evaluate_expression", enrichResult.ErrorCode())
				assert.Equal(t, "Error evaluating custom expression", enrichResult.ErrorMessage())
			})

			t.Run("With a recurring billable metric and no subscription active at the event timestamp", func(t *testing.T) {
				testEnv := setupEnrichmentTestEnv(t, mode.useCache)
				defer testEnv.Cleanup()

				orgID := "1a901a90-1a90-1a90-1a90-1a901a901a90"

				// Event dated 2025-03-03
				event := models.Event{
					OrganizationID:         orgID,
					ExternalSubscriptionID: "sub_id",
					Code:                   "api_calls",
					Timestamp:              1741007009.0,
					Source:                 "SQS",
				}

				bm := &models.BillableMetric{
					ID:              "bm123",
					OrganizationID:  event.OrganizationID,
					Code:            event.Code,
					AggregationType: models.AggregationTypeCount,
					Recurring:       true,
					CreatedAt:       utils.NowNullTime(),
					UpdatedAt:       utils.NowNullTime(),
				}
				testEnv.DataStore.SetBillableMetric(bm)

				// Subscription started after the event timestamp but is currently active,
				// so it is only found when falling back on time.Now().
				sub := &models.Subscription{
					ID:             "sub123",
					OrganizationID: &event.OrganizationID,
					ExternalID:     event.ExternalSubscriptionID,
					PlanID:         "plan_id",
					StartedAt:      utils.NewNullTime(time.Unix(1751000000, 0)),
				}
				// First lookup (event timestamp) misses, fallback lookup (now) hits.
				testEnv.DataStore.ExpectSubscriptionNotFound()
				testEnv.DataStore.SetSubscription(sub)

				enrichResult := testEnv.EventProcessor.EnrichEvent(&event)
				assert.True(t, enrichResult.Success())

				eventResult := enrichResult.Value()
				assert.NotNil(t, eventResult.Subscription)
				assert.Equal(t, "sub123", eventResult.SubscriptionID)
				assert.Equal(t, "plan_id", eventResult.PlanID)
			})

			t.Run("With a non-recurring billable metric and no subscription active at the event timestamp", func(t *testing.T) {
				testEnv := setupEnrichmentTestEnv(t, mode.useCache)
				defer testEnv.Cleanup()

				orgID := "1a901a90-1a90-1a90-1a90-1a901a901a90"

				event := models.Event{
					OrganizationID:         orgID,
					ExternalSubscriptionID: "sub_id",
					Code:                   "api_calls",
					Timestamp:              1741007009.0,
					Source:                 "SQS",
				}

				bm := &models.BillableMetric{
					ID:              "bm123",
					OrganizationID:  event.OrganizationID,
					Code:            event.Code,
					AggregationType: models.AggregationTypeCount,
					Recurring:       false,
					CreatedAt:       utils.NowNullTime(),
					UpdatedAt:       utils.NowNullTime(),
				}
				testEnv.DataStore.SetBillableMetric(bm)

				// A currently active subscription exists but started after the event
				// timestamp. Since the metric is not recurring, no fallback happens and
				// the event is enriched without a subscription (a single lookup, at the
				// event timestamp, that misses).
				if mode.useCache {
					// In cache mode the timestamp filtering excludes the subscription
					// because it started after the event timestamp.
					sub := &models.Subscription{
						ID:             "sub123",
						OrganizationID: &event.OrganizationID,
						ExternalID:     event.ExternalSubscriptionID,
						PlanID:         "plan_id",
						StartedAt:      utils.NewNullTime(time.Unix(1751000000, 0)),
					}
					testEnv.DataStore.SetSubscription(sub)
				} else {
					testEnv.DataStore.ExpectSubscriptionNotFound()
				}

				enrichResult := testEnv.EventProcessor.EnrichEvent(&event)
				assert.True(t, enrichResult.Success())

				eventResult := enrichResult.Value()
				assert.Nil(t, eventResult.Subscription)
				assert.Equal(t, "", eventResult.SubscriptionID)
			})

			t.Run("With usage attribution types", func(t *testing.T) {
				testEnv := setupEnrichmentTestEnv(t, mode.useCache)
				defer testEnv.Cleanup()

				orgID := "1a901a90-1a90-1a90-1a90-1a901a901a90"

				event := models.Event{
					OrganizationID:         orgID,
					ExternalSubscriptionID: "sub_id",
					Code:                   "tokens",
					Timestamp:              1741007009.0,
					Source:                 "SQS",
					Properties: map[string]any{
						"tokens":        "1000",
						"department_id": "rnd",
						"userId":        "alice",
						"model":         "opus",
					},
				}

				bm := &models.BillableMetric{
					ID:                       "bm123",
					OrganizationID:           orgID,
					Code:                     event.Code,
					AggregationType:          models.AggregationTypeSum,
					FieldName:                "tokens",
					HasUsageAttributionTypes: true,
					CreatedAt:                utils.NowNullTime(),
					UpdatedAt:                utils.NowNullTime(),
				}
				testEnv.DataStore.SetBillableMetric(bm)

				sub := &models.Subscription{
					ID:             "sub123",
					OrganizationID: &orgID,
					ExternalID:     event.ExternalSubscriptionID,
					PlanID:         "plan_id",
					StartedAt:      utils.NewNullTime(time.Unix(1700000000, 0)),
				}
				testEnv.DataStore.SetSubscription(sub)

				testEnv.DataStore.SetUsageAttributionTypes(
					&models.UsageAttributionType{Code: "department", AttributionKeys: utils.StringArray{"department_id"}},
					&models.UsageAttributionType{Code: "user", AttributionKeys: utils.StringArray{"user_id", "userId"}},
					&models.UsageAttributionType{Code: "model", AttributionKeys: utils.StringArray{"model"}},
					&models.UsageAttributionType{Code: "region", AttributionKeys: utils.StringArray{"region"}},
				)

				enrichResult := testEnv.EventProcessor.EnrichEvent(&event)
				require.True(t, enrichResult.Success())

				if mode.useCache {
					assert.Nil(t, enrichResult.Value().AttributionLabels)
				} else {
					assert.Equal(
						t,
						map[string]string{"department": "rnd", "user": "alice", "model": "opus"},
						enrichResult.Value().AttributionLabels,
					)
				}
				assert.Equal(t, "1000", *enrichResult.Value().Value)
			})

			t.Run("Without usage attribution types", func(t *testing.T) {
				testEnv := setupEnrichmentTestEnv(t, mode.useCache)
				defer testEnv.Cleanup()

				orgID := "1a901a90-1a90-1a90-1a90-1a901a901a90"

				event := models.Event{
					OrganizationID:         orgID,
					ExternalSubscriptionID: "sub_id",
					Code:                   "tokens",
					Timestamp:              1741007009.0,
					Source:                 "SQS",
					Properties:             map[string]any{"tokens": "1000", "user_id": "alice"},
				}

				bm := &models.BillableMetric{
					ID:              "bm123",
					OrganizationID:  orgID,
					Code:            event.Code,
					AggregationType: models.AggregationTypeSum,
					FieldName:       "tokens",
					CreatedAt:       utils.NowNullTime(),
					UpdatedAt:       utils.NowNullTime(),
				}
				testEnv.DataStore.SetBillableMetric(bm)
				testEnv.DataStore.ExpectSubscriptionNotFound()

				// Registered, but not queried: the billable metric tells the organization has none.
				testEnv.DataStore.SetUsageAttributionTypes(
					&models.UsageAttributionType{Code: "user", AttributionKeys: utils.StringArray{"user_id"}},
				)

				enrichResult := testEnv.EventProcessor.EnrichEvent(&event)
				require.True(t, enrichResult.Success())
				assert.Nil(t, enrichResult.Value().AttributionLabels)
			})

			if !mode.useCache {
				t.Run("When usage attribution types cannot be fetched", func(t *testing.T) {
					testEnv := setupEnrichmentTestEnv(t, mode.useCache)
					defer testEnv.Cleanup()

					orgID := "1a901a90-1a90-1a90-1a90-1a901a901a90"

					event := models.Event{
						OrganizationID:         orgID,
						ExternalSubscriptionID: "sub_id",
						Code:                   "tokens",
						Timestamp:              1741007009.0,
						Source:                 "SQS",
						Properties:             map[string]any{"tokens": "1000", "user_id": "alice"},
					}

					bm := &models.BillableMetric{
						ID:                       "bm123",
						OrganizationID:           orgID,
						Code:                     event.Code,
						AggregationType:          models.AggregationTypeSum,
						FieldName:                "tokens",
						HasUsageAttributionTypes: true,
						CreatedAt:                utils.NowNullTime(),
						UpdatedAt:                utils.NowNullTime(),
					}
					testEnv.DataStore.SetBillableMetric(bm)
					testEnv.DataStore.ExpectSubscriptionNotFound()
					testEnv.DataStore.ExpectUsageAttributionTypesError()

					enrichResult := testEnv.EventProcessor.EnrichEvent(&event)

					// Events processed with the cache do not look the types up.
					if mode.useCache {
						require.True(t, enrichResult.Success())
						assert.Nil(t, enrichResult.Value().AttributionLabels)
						return
					}

					require.True(t, enrichResult.Failure())
					assert.True(t, enrichResult.IsRetryable())
					assert.Equal(t, "fetch_usage_attribution_types", enrichResult.ErrorCode())
				})

				t.Run("When a custom expression overwrites an attribution key", func(t *testing.T) {
					testEnv := setupEnrichmentTestEnv(t, mode.useCache)
					defer testEnv.Cleanup()

					orgID := "1a901a90-1a90-1a90-1a90-1a901a901a90"

					event := models.Event{
						OrganizationID:         orgID,
						ExternalSubscriptionID: "sub_id",
						Code:                   "tokens",
						Timestamp:              1741007009.0,
						Source:                 "SQS",
						Properties:             map[string]any{"units": 3, "user_id": "alice"},
					}

					bm := &models.BillableMetric{
						ID:                       "bm123",
						OrganizationID:           orgID,
						Code:                     event.Code,
						AggregationType:          models.AggregationTypeSum,
						FieldName:                "user_id",
						Expression:               "event.properties.units * 2",
						HasUsageAttributionTypes: true,
						CreatedAt:                utils.NowNullTime(),
						UpdatedAt:                utils.NowNullTime(),
					}
					testEnv.DataStore.SetBillableMetric(bm)
					testEnv.DataStore.ExpectSubscriptionNotFound()
					testEnv.DataStore.SetUsageAttributionTypes(
						&models.UsageAttributionType{Code: "user", AttributionKeys: utils.StringArray{"user_id"}},
					)

					enrichResult := testEnv.EventProcessor.EnrichEvent(&event)
					require.True(t, enrichResult.Success())
					assert.Equal(t, "6", *enrichResult.Value().Value)
					assert.Equal(t, map[string]string{"user": "alice"}, enrichResult.Value().AttributionLabels)
				})
			}
		})
	}
}

func TestHasPayInAdvanceCharge(t *testing.T) {
	testModes := []struct {
		name     string
		useCache bool
	}{
		{"WithCache", true},
		{"WithoutCache", false},
	}

	for _, mode := range testModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Run("Without billable metric", func(t *testing.T) {
				testEnv := setupEnrichmentTestEnv(t, mode.useCache)
				defer testEnv.Cleanup()

				enrichedEvent := &models.EnrichedEvent{
					OrganizationID: "org-123",
					PlanID:         "plan-123",
				}

				result := testEnv.EventProcessor.HasPayInAdvanceCharge(enrichedEvent)
				assert.True(t, result.Success())
				assert.False(t, result.Value())
			})

			t.Run("Without plan", func(t *testing.T) {
				testEnv := setupEnrichmentTestEnv(t, mode.useCache)
				defer testEnv.Cleanup()

				enrichedEvent := &models.EnrichedEvent{
					OrganizationID: "org-123",
					BillableMetric: &models.BillableMetric{ID: "bm-123"},
				}

				result := testEnv.EventProcessor.HasPayInAdvanceCharge(enrichedEvent)
				assert.True(t, result.Success())
				assert.False(t, result.Value())
			})

			t.Run("With a charge charged in advance", func(t *testing.T) {
				testEnv := setupEnrichmentTestEnv(t, mode.useCache)
				defer testEnv.Cleanup()

				testEnv.DataStore.SetCharge(&models.Charge{
					ID:               "charge-123",
					OrganizationID:   "org-123",
					PlanID:           "plan-123",
					BillableMetricID: "bm-123",
					PayInAdvance:     true,
					CreatedAt:        utils.NowNullTime(),
					UpdatedAt:        utils.NowNullTime(),
				})

				enrichedEvent := &models.EnrichedEvent{
					OrganizationID: "org-123",
					PlanID:         "plan-123",
					BillableMetric: &models.BillableMetric{ID: "bm-123"},
				}

				result := testEnv.EventProcessor.HasPayInAdvanceCharge(enrichedEvent)
				assert.True(t, result.Success())
				assert.True(t, result.Value())
			})

			t.Run("Without any charge charged in advance", func(t *testing.T) {
				testEnv := setupEnrichmentTestEnv(t, mode.useCache)
				defer testEnv.Cleanup()

				testEnv.DataStore.SetCharge(&models.Charge{
					ID:               "charge-123",
					OrganizationID:   "org-123",
					PlanID:           "plan-123",
					BillableMetricID: "bm-123",
					PayInAdvance:     false,
					CreatedAt:        utils.NowNullTime(),
					UpdatedAt:        utils.NowNullTime(),
				})

				enrichedEvent := &models.EnrichedEvent{
					OrganizationID: "org-123",
					PlanID:         "plan-123",
					BillableMetric: &models.BillableMetric{ID: "bm-123"},
				}

				result := testEnv.EventProcessor.HasPayInAdvanceCharge(enrichedEvent)
				assert.True(t, result.Success())
				assert.False(t, result.Value())
			})
		})
	}
}

func TestEnrichEventWalletStamp(t *testing.T) {
	orgID := "1a901a90-1a90-1a90-1a90-1a901a901a90"
	customerID := "1a901a90-1a90-1a90-1a90-1a901a901a91"
	eventTime := time.Unix(1741007009, 0).UTC()
	walletCode := "wallet_a"

	newEvent := func(properties map[string]any) *models.Event {
		return &models.Event{
			OrganizationID:         orgID,
			ExternalSubscriptionID: "sub_id",
			Code:                   "api_calls",
			Timestamp:              1741007009.0,
			Source:                 "SQS",
			Properties:             properties,
		}
	}

	newMetric := func(flagged bool) *models.BillableMetric {
		return &models.BillableMetric{
			ID:                       "bm123",
			OrganizationID:           orgID,
			Code:                     "api_calls",
			AggregationType:          models.AggregationTypeCount,
			HasTopPrioWalletStamping: flagged,
			CreatedAt:                utils.NowNullTime(),
			UpdatedAt:                utils.NowNullTime(),
		}
	}

	newSub := func() *models.Subscription {
		return &models.Subscription{
			ID:             "sub123",
			OrganizationID: &orgID,
			CustomerID:     customerID,
			ExternalID:     "sub_id",
			PlanID:         "plan_id",
			StartedAt:      utils.NewNullTime(time.Unix(1700000000, 0)),
		}
	}

	t.Run("stamps an event without a code", func(t *testing.T) {
		cases := []struct {
			name       string
			properties map[string]any
			expected   map[string]any
		}{
			{"absent key", map[string]any{"user": "alice"}, map[string]any{"user": "alice", "target_wallet_code": "wallet_a"}},
			{"JSON null", map[string]any{"target_wallet_code": nil}, map[string]any{"target_wallet_code": "wallet_a"}},
			{"blank string", map[string]any{"target_wallet_code": ""}, map[string]any{"target_wallet_code": "wallet_a"}},
			{"whitespace string", map[string]any{"target_wallet_code": "  "}, map[string]any{"target_wallet_code": "wallet_a"}},
			{"nil properties", nil, map[string]any{"target_wallet_code": "wallet_a"}},
			{"empty properties", map[string]any{}, map[string]any{"target_wallet_code": "wallet_a"}},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				testEnv := setupEnrichmentTestEnv(t, false)
				defer testEnv.Cleanup()

				event := newEvent(tc.properties)
				testEnv.DataStore.SetBillableMetric(newMetric(true))
				testEnv.DataStore.SetSubscription(newSub())
				testEnv.DataStore.SetWalletStamp(customerID, eventTime, &walletCode)

				result := testEnv.EventProcessor.EnrichEvent(event)

				require.True(t, result.Success())
				assert.Equal(t, tc.expected, result.Value().Properties)
			})
		}
	})

	t.Run("does not stamp the raw event sent to the dead letter topic", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t, false)
		defer testEnv.Cleanup()

		event := newEvent(map[string]any{"user": "alice"})
		testEnv.DataStore.SetBillableMetric(newMetric(true))
		testEnv.DataStore.SetSubscription(newSub())
		testEnv.DataStore.SetWalletStamp(customerID, eventTime, &walletCode)

		result := testEnv.EventProcessor.EnrichEvent(event)

		require.True(t, result.Success())
		assert.Equal(t, "wallet_a", result.Value().Properties["target_wallet_code"])
		assert.Equal(t, map[string]any{"user": "alice"}, event.Properties)
		assert.Equal(t, map[string]any{"user": "alice"}, result.Value().InitialEvent.Properties)
	})

	t.Run("keeps a code sent by the client and runs no stamp query", func(t *testing.T) {
		for _, sent := range []any{"wallet_b", " wallet_b ", 12.0, true} {
			testEnv := setupEnrichmentTestEnv(t, false)

			event := newEvent(map[string]any{"target_wallet_code": sent})
			testEnv.DataStore.SetBillableMetric(newMetric(true))
			testEnv.DataStore.SetSubscription(newSub())

			result := testEnv.EventProcessor.EnrichEvent(event)

			require.True(t, result.Success())
			assert.Equal(t, sent, result.Value().Properties["target_wallet_code"])
			testEnv.Cleanup()
		}
	})

	t.Run("runs no stamp query for an unflagged organization", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t, false)
		defer testEnv.Cleanup()

		event := newEvent(map[string]any{"user": "alice"})
		testEnv.DataStore.SetBillableMetric(newMetric(false))
		testEnv.DataStore.SetSubscription(newSub())

		result := testEnv.EventProcessor.EnrichEvent(event)

		require.True(t, result.Success())
		assert.Equal(t, map[string]any{"user": "alice"}, result.Value().Properties)
	})

	t.Run("runs no stamp query when no subscription is found", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t, false)
		defer testEnv.Cleanup()

		event := newEvent(map[string]any{})
		testEnv.DataStore.SetBillableMetric(newMetric(true))
		testEnv.DataStore.ExpectSubscriptionNotFound()

		result := testEnv.EventProcessor.EnrichEvent(event)

		require.True(t, result.Success())
		assert.Nil(t, result.Value().Subscription)
		assert.Equal(t, map[string]any{}, result.Value().Properties)
	})

	t.Run("runs no stamp query without a customer id", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t, false)
		defer testEnv.Cleanup()

		sub := newSub()
		sub.CustomerID = ""
		event := newEvent(map[string]any{})
		testEnv.DataStore.SetBillableMetric(newMetric(true))
		testEnv.DataStore.SetSubscription(sub)

		result := testEnv.EventProcessor.EnrichEvent(event)

		require.True(t, result.Success())
		assert.Equal(t, map[string]any{}, result.Value().Properties)
	})

	t.Run("leaves the properties alone when no stamp is in effect", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t, false)
		defer testEnv.Cleanup()

		event := newEvent(nil)
		testEnv.DataStore.SetBillableMetric(newMetric(true))
		testEnv.DataStore.SetSubscription(newSub())
		testEnv.DataStore.SetWalletStamp(customerID, eventTime, nil)

		result := testEnv.EventProcessor.EnrichEvent(event)

		require.True(t, result.Success())
		assert.Nil(t, result.Value().Properties)
	})

	t.Run("fails with a retryable error when the stamp query fails", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t, false)
		defer testEnv.Cleanup()

		event := newEvent(map[string]any{})
		testEnv.DataStore.SetBillableMetric(newMetric(true))
		testEnv.DataStore.SetSubscription(newSub())
		testEnv.DataStore.ExpectWalletStampError()

		result := testEnv.EventProcessor.EnrichEvent(event)

		require.True(t, result.Failure())
		assert.True(t, result.IsRetryable())
		assert.Equal(t, "fetch_wallet_stamp", result.ErrorCode())
	})

	t.Run("stamps from the history at the event timestamp when the subscription comes from the recurring fallback", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t, false)
		defer testEnv.Cleanup()

		metric := newMetric(true)
		metric.Recurring = true
		event := newEvent(map[string]any{})
		testEnv.DataStore.SetBillableMetric(metric)
		testEnv.DataStore.ExpectSubscriptionNotFound()
		testEnv.DataStore.SetSubscription(newSub())
		testEnv.DataStore.SetWalletStamp(customerID, eventTime, &walletCode)

		result := testEnv.EventProcessor.EnrichEvent(event)

		require.True(t, result.Success())
		assert.Equal(t, "wallet_a", result.Value().Properties["target_wallet_code"])
	})

	t.Run("gives the same code when the same event is enriched twice", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t, false)
		defer testEnv.Cleanup()

		event := newEvent(map[string]any{})
		for range 2 {
			testEnv.DataStore.SetBillableMetric(newMetric(true))
			testEnv.DataStore.SetSubscription(newSub())
			testEnv.DataStore.SetWalletStamp(customerID, eventTime, &walletCode)

			result := testEnv.EventProcessor.EnrichEvent(event)

			require.True(t, result.Success())
			assert.Equal(t, "wallet_a", result.Value().Properties["target_wallet_code"])
		}
		assert.Empty(t, event.Properties)
	})

	t.Run("does not stamp without a database store", func(t *testing.T) {
		service := &EventEnrichmentService{}
		enriched := &models.EnrichedEvent{
			Properties:     map[string]any{},
			BillableMetric: newMetric(true),
		}

		result := service.enrichWithWalletStamp(enriched, newSub())

		require.True(t, result.Success())
		assert.False(t, result.Value())
		assert.Empty(t, enriched.Properties)
	})

	t.Run("does not stamp and does not panic with the in memory cache", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t, true)
		defer testEnv.Cleanup()

		event := newEvent(nil)
		testEnv.DataStore.SetBillableMetric(newMetric(true))
		testEnv.DataStore.SetSubscription(newSub())

		result := testEnv.EventProcessor.EnrichEvent(event)

		require.True(t, result.Success())
		assert.Nil(t, result.Value().Properties)
	})
}

func TestHasTargetWalletCode(t *testing.T) {
	raw, err := os.ReadFile("../../models/testdata/wallet_stamp_parity.json")
	require.NoError(t, err)

	var fixtures struct {
		BlankCodeCases struct {
			Cases []struct {
				Name       string         `json:"name"`
				Properties map[string]any `json:"properties"`
				Stamps     bool           `json:"stamps"`
			} `json:"cases"`
		} `json:"blank_code_cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &fixtures))
	require.NotEmpty(t, fixtures.BlankCodeCases.Cases)

	for _, tc := range fixtures.BlankCodeCases.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			assert.Equal(t, !tc.Stamps, hasTargetWalletCode(tc.Properties))
		})
	}
}
