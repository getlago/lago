package events_processor

import (
	"testing"
	"time"

	"github.com/getlago/lago/events-processor/models"
	"github.com/getlago/lago/events-processor/tests"
	"github.com/getlago/lago/events-processor/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type enrichmentTestEnv struct {
	EventProcessor *EventEnrichmentService
	DataStore      *MockDataStore
	Cleanup        func()
}

func setupEnrichmentTestEnv(t *testing.T) *enrichmentTestEnv {
	mockedStore, cleanup := tests.SetupMockStore(t)
	dataStore := &MockDataStore{mock: mockedStore, t: t}
	processor := NewEventEnrichmentService(models.NewApiStore(mockedStore.DB))

	return &enrichmentTestEnv{
		EventProcessor: processor,
		DataStore:      dataStore,
		Cleanup:        cleanup,
	}
}

func TestEnrichEvent(t *testing.T) {
	t.Run("Without Billable Metric", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t)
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
		assert.Equal(t, "record not found", result.ErrorMsg())
		assert.Equal(t, "fetch_billable_metric", result.ErrorCode())
		assert.Equal(t, "Error fetching billable metric", result.ErrorMessage())
	})

	t.Run("When timestamp is invalid", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t)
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
		testEnv := setupEnrichmentTestEnv(t)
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
		testEnv := setupEnrichmentTestEnv(t)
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
		testEnv := setupEnrichmentTestEnv(t)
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
		testEnv.DataStore.ExpectSubscriptionNotFound()

		enrichResult := testEnv.EventProcessor.EnrichEvent(&event)
		assert.True(t, enrichResult.Success())

		eventResult := enrichResult.Value()
		assert.Nil(t, eventResult.Subscription)
		assert.Equal(t, "", eventResult.SubscriptionID)
	})

	t.Run("With usage attribution types", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t)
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

		assert.Equal(
			t,
			map[string]string{"department": "rnd", "user": "alice", "model": "opus"},
			enrichResult.Value().AttributionLabels,
		)
		assert.Equal(t, "1000", *enrichResult.Value().Value)
	})

	t.Run("Without usage attribution types", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t)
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

	t.Run("When usage attribution types cannot be fetched", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t)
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

		require.True(t, enrichResult.Failure())
		assert.True(t, enrichResult.IsRetryable())
		assert.Equal(t, "fetch_usage_attribution_types", enrichResult.ErrorCode())
	})

	t.Run("When a custom expression overwrites an attribution key", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t)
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

func TestHasPayInAdvanceCharge(t *testing.T) {
	t.Run("Without billable metric", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t)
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
		testEnv := setupEnrichmentTestEnv(t)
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
		testEnv := setupEnrichmentTestEnv(t)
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
		testEnv := setupEnrichmentTestEnv(t)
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
}

func TestEnrichEventTopWallet(t *testing.T) {
	orgID := "1a901a90-1a90-1a90-1a90-1a901a901a90"
	customerID := "1a901a90-1a90-1a90-1a90-1a901a901a91"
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
			{"whitespace string", map[string]any{"target_wallet_code": " \t\n"}, map[string]any{"target_wallet_code": "wallet_a"}},
			{"nil properties", nil, map[string]any{"target_wallet_code": "wallet_a"}},
			{"empty properties", map[string]any{}, map[string]any{"target_wallet_code": "wallet_a"}},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				testEnv := setupEnrichmentTestEnv(t)
				defer testEnv.Cleanup()

				event := newEvent(tc.properties)
				testEnv.DataStore.SetBillableMetric(newMetric(true))
				testEnv.DataStore.SetSubscription(newSub())
				testEnv.DataStore.SetTopWalletCode(newSub(), newMetric(true).ID, &walletCode)

				result := testEnv.EventProcessor.EnrichEvent(event)

				require.True(t, result.Success())
				assert.Equal(t, tc.expected, result.Value().Properties)
			})
		}
	})

	t.Run("does not stamp the raw event sent to the dead letter topic", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t)
		defer testEnv.Cleanup()

		event := newEvent(map[string]any{"user": "alice"})
		testEnv.DataStore.SetBillableMetric(newMetric(true))
		testEnv.DataStore.SetSubscription(newSub())
		testEnv.DataStore.SetTopWalletCode(newSub(), newMetric(true).ID, &walletCode)

		result := testEnv.EventProcessor.EnrichEvent(event)

		require.True(t, result.Success())
		assert.Equal(t, "wallet_a", result.Value().Properties["target_wallet_code"])
		assert.Equal(t, map[string]any{"user": "alice"}, event.Properties)
		assert.Equal(t, map[string]any{"user": "alice"}, result.Value().InitialEvent.Properties)
	})

	t.Run("keeps a code sent by the client and does not query the top wallet", func(t *testing.T) {
		for _, sent := range []any{"wallet_b", " wallet_b ", 12.0, false} {
			testEnv := setupEnrichmentTestEnv(t)

			event := newEvent(map[string]any{"target_wallet_code": sent})
			testEnv.DataStore.SetBillableMetric(newMetric(true))
			testEnv.DataStore.SetSubscription(newSub())

			result := testEnv.EventProcessor.EnrichEvent(event)

			require.True(t, result.Success())
			assert.Equal(t, sent, result.Value().Properties["target_wallet_code"])
			testEnv.Cleanup()
		}
	})

	t.Run("does not query the top wallet for an unflagged organization", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t)
		defer testEnv.Cleanup()

		event := newEvent(map[string]any{"user": "alice"})
		testEnv.DataStore.SetBillableMetric(newMetric(false))
		testEnv.DataStore.SetSubscription(newSub())

		result := testEnv.EventProcessor.EnrichEvent(event)

		require.True(t, result.Success())
		assert.Equal(t, map[string]any{"user": "alice"}, result.Value().Properties)
	})

	t.Run("does not query the top wallet when no subscription is found", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t)
		defer testEnv.Cleanup()

		event := newEvent(map[string]any{})
		testEnv.DataStore.SetBillableMetric(newMetric(true))
		testEnv.DataStore.ExpectSubscriptionNotFound()

		result := testEnv.EventProcessor.EnrichEvent(event)

		require.True(t, result.Success())
		assert.Nil(t, result.Value().Subscription)
		assert.Equal(t, map[string]any{}, result.Value().Properties)
	})

	t.Run("leaves the properties alone when the customer has no top wallet", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t)
		defer testEnv.Cleanup()

		event := newEvent(nil)
		testEnv.DataStore.SetBillableMetric(newMetric(true))
		testEnv.DataStore.SetSubscription(newSub())
		testEnv.DataStore.SetTopWalletCode(newSub(), newMetric(true).ID, nil)

		result := testEnv.EventProcessor.EnrichEvent(event)

		require.True(t, result.Success())
		assert.Nil(t, result.Value().Properties)
	})

	t.Run("fails with a retryable error when the top wallet query fails", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t)
		defer testEnv.Cleanup()

		event := newEvent(map[string]any{})
		testEnv.DataStore.SetBillableMetric(newMetric(true))
		testEnv.DataStore.SetSubscription(newSub())
		testEnv.DataStore.ExpectTopWalletCodeError()

		result := testEnv.EventProcessor.EnrichEvent(event)

		require.True(t, result.Failure())
		assert.True(t, result.IsRetryable())
		assert.Equal(t, "fetch_top_wallet_code", result.ErrorCode())
	})

	t.Run("stamps an event of a sum metric", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t)
		defer testEnv.Cleanup()

		metric := newMetric(true)
		metric.AggregationType = models.AggregationTypeSum
		metric.FieldName = "tokens"
		event := newEvent(map[string]any{"tokens": "5"})
		testEnv.DataStore.SetBillableMetric(metric)
		testEnv.DataStore.SetSubscription(newSub())
		testEnv.DataStore.SetTopWalletCode(newSub(), newMetric(true).ID, &walletCode)

		result := testEnv.EventProcessor.EnrichEvent(event)

		require.True(t, result.Success())
		assert.Equal(t, "wallet_a", result.Value().Properties["target_wallet_code"])
	})

	t.Run("does not query the top wallet for a metric that does not add up across wallets", func(t *testing.T) {
		cases := []struct {
			name            string
			aggregationType models.AggregationType
			recurring       bool
		}{
			{"recurring sum", models.AggregationTypeSum, true},
			{"recurring unique count", models.AggregationTypeUniqueCount, true},
			{"max", models.AggregationTypeMax, false},
			{"unique count", models.AggregationTypeUniqueCount, false},
			{"weighted sum", models.AggregationTypeWeightedSum, false},
			{"latest", models.AggregationTypeLatest, false},
			{"custom", models.AggregationTypeCustom, false},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				testEnv := setupEnrichmentTestEnv(t)
				defer testEnv.Cleanup()

				metric := newMetric(true)
				metric.AggregationType = tc.aggregationType
				metric.Recurring = tc.recurring
				metric.FieldName = "tokens"
				event := newEvent(map[string]any{"tokens": "5"})
				testEnv.DataStore.SetBillableMetric(metric)
				testEnv.DataStore.SetSubscription(newSub())

				result := testEnv.EventProcessor.EnrichEvent(event)

				require.True(t, result.Success())
				assert.Equal(t, map[string]any{"tokens": "5"}, result.Value().Properties)
			})
		}
	})

	t.Run("gives an event processed again the wallet on top at that time", func(t *testing.T) {
		testEnv := setupEnrichmentTestEnv(t)
		defer testEnv.Cleanup()

		event := newEvent(map[string]any{})
		for _, code := range []string{"wallet_a", "wallet_b"} {
			testEnv.DataStore.SetBillableMetric(newMetric(true))
			testEnv.DataStore.SetSubscription(newSub())
			testEnv.DataStore.SetTopWalletCode(newSub(), newMetric(true).ID, &code)

			result := testEnv.EventProcessor.EnrichEvent(event)

			require.True(t, result.Success())
			assert.Equal(t, code, result.Value().Properties["target_wallet_code"])
		}
		assert.Empty(t, event.Properties)
	})
}
