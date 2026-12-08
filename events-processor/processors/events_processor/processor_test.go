package events_processor

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
	"gorm.io/gorm"

	"github.com/getlago/lago/events-processor/cache"
	"github.com/getlago/lago/events-processor/models"
	"github.com/getlago/lago/events-processor/processors/pipeline"
	"github.com/getlago/lago/events-processor/utils"

	"github.com/getlago/lago/events-processor/tests"
)

type testProducerService struct {
	enrichedProducer   *tests.MockMessageProducer
	inAdvanceProducer  *tests.MockMessageProducer
	deadLetterProducer *tests.MockMessageProducer
	producerService    *EventProducerService

	attributionValuesProducer *tests.MockMessageProducer
}

func setupProducers() *testProducerService {
	enrichedProducer := tests.MockMessageProducer{}
	inAdvanceProducer := tests.MockMessageProducer{}
	deadLetterProducer := tests.MockMessageProducer{}

	producerService := NewEventProducerService(
		&enrichedProducer,
		&inAdvanceProducer,
		&deadLetterProducer,
	)

	return &testProducerService{
		enrichedProducer:   &enrichedProducer,
		inAdvanceProducer:  &inAdvanceProducer,
		deadLetterProducer: &deadLetterProducer,
		producerService:    producerService,

		attributionValuesProducer: &tests.MockMessageProducer{},
	}
}

// DataStore abstracts cache vs DB mock setup
type DataStore interface {
	SetBillableMetric(bm *models.BillableMetric)
	SetSubscription(sub *models.Subscription)
	SetCharge(charge *models.Charge)
	SetUsageAttributionTypes(types ...*models.UsageAttributionType)
	ExpectUsageAttributionTypesError()
	SetWalletStamp(customerID string, timestamp time.Time, walletCode *string)
	ExpectWalletStampError()
	ExpectSubscriptionNotFound()
	ExpectSubscriptionError()
	ExpectBillableMetricNotFound()
}

// CacheDataStore wraps cache for test setup
type CacheDataStore struct {
	cache *cache.Cache
	t     *testing.T
}

func (s *CacheDataStore) SetBillableMetric(bm *models.BillableMetric) {
	result := s.cache.SetBillableMetric(bm)
	require.True(s.t, result.Success())
}

func (s *CacheDataStore) SetSubscription(sub *models.Subscription) {
	result := s.cache.SetSubscription(sub)
	require.True(s.t, result.Success())
}

func (s *CacheDataStore) SetCharge(charge *models.Charge) {
	result := s.cache.SetCharge(charge)
	require.True(s.t, result.Success())
}

// Usage attribution types are not cached: events processed with the cache get no labels.
func (s *CacheDataStore) SetUsageAttributionTypes(types ...*models.UsageAttributionType) {}

func (s *CacheDataStore) ExpectUsageAttributionTypesError() {}

// Wallet stamps are not cached: events processed with the cache are never stamped.
func (s *CacheDataStore) SetWalletStamp(customerID string, timestamp time.Time, walletCode *string) {}
func (s *CacheDataStore) ExpectWalletStampError()                                                   {}
func (s *CacheDataStore) ExpectSubscriptionNotFound()                                               {}
func (s *CacheDataStore) ExpectSubscriptionError()                                                  {}
func (s *CacheDataStore) ExpectBillableMetricNotFound()                                             {}

// MockDataStore wraps SQL mock for test setup
type MockDataStore struct {
	mock *tests.MockedStore
	t    *testing.T
}

func (s *MockDataStore) SetBillableMetric(bm *models.BillableMetric) {
	columns := []string{"id", "organization_id", "code", "aggregation_type", "recurring", "field_name", "expression", "created_at", "updated_at", "deleted_at", "has_usage_attribution_types", "has_top_prio_wallet_stamping"}
	rows := sqlmock.NewRows(columns).
		AddRow(bm.ID, bm.OrganizationID, bm.Code, bm.AggregationType, bm.Recurring, bm.FieldName, bm.Expression, bm.CreatedAt, bm.UpdatedAt, bm.DeletedAt, bm.HasUsageAttributionTypes, bm.HasTopPrioWalletStamping)
	s.mock.SQLMock.ExpectQuery(".* FROM \"billable_metrics\".*").WillReturnRows(rows)
}

func (s *MockDataStore) SetSubscription(sub *models.Subscription) {
	columns := []string{"id", "customer_id", "external_id", "plan_id", "created_at", "updated_at", "terminated_at"}
	rows := sqlmock.NewRows(columns).
		AddRow(sub.ID, sub.CustomerID, sub.ExternalID, sub.PlanID, sub.CreatedAt, sub.UpdatedAt, sub.TerminatedAt)
	s.mock.SQLMock.ExpectQuery(".* FROM \"subscriptions\".*").WillReturnRows(rows)
}

// SetCharge registers the pay in advance charge lookup. The mock does not evaluate the WHERE
// clause, so the charge is only returned when it is actually charged in advance.
func (s *MockDataStore) SetCharge(charge *models.Charge) {
	rows := sqlmock.NewRows([]string{"id"})
	if charge.PayInAdvance {
		rows.AddRow(charge.ID)
	}
	s.mock.SQLMock.ExpectQuery(".* FROM \"charges\".*").WillReturnRows(rows)
}

// SetUsageAttributionTypes registers the organization's usage attribution types lookup, that events
// go through once their subscription is resolved, when their billable metric has HasUsageAttributionTypes.
func (s *MockDataStore) SetUsageAttributionTypes(types ...*models.UsageAttributionType) {
	rows := sqlmock.NewRows([]string{"code", "attribution_keys"})
	for _, uat := range types {
		rows.AddRow(uat.Code, uat.AttributionKeys)
	}
	s.mock.SQLMock.ExpectQuery(".* FROM \"usage_attribution_types\".*").WillReturnRows(rows)
}

type utcTimeArg struct {
	expected time.Time
}

func (a utcTimeArg) Match(value driver.Value) bool {
	actual, ok := value.(time.Time)
	return ok && actual.Equal(a.expected) && actual.Location() == time.UTC
}

// SetWalletStamp registers the wallet stamp lookup for the customer at the millisecond truncated timestamp.
// A nil wallet code returns no row.
func (s *MockDataStore) SetWalletStamp(customerID string, timestamp time.Time, walletCode *string) {
	rows := sqlmock.NewRows([]string{"wallet_code"})
	if walletCode != nil {
		rows.AddRow(*walletCode)
	}
	s.mock.SQLMock.ExpectQuery(".* FROM \"wallet_stamps\".*").WithArgs(customerID, utcTimeArg{expected: timestamp}, 1).WillReturnRows(rows)
}

func (s *MockDataStore) ExpectWalletStampError() {
	s.mock.SQLMock.ExpectQuery(".* FROM \"wallet_stamps\".*").WillReturnError(gorm.ErrInvalidDB)
}

func (s *MockDataStore) ExpectUsageAttributionTypesError() {
	s.mock.SQLMock.ExpectQuery(".* FROM \"usage_attribution_types\".*").WillReturnError(gorm.ErrInvalidDB)
}

func (s *MockDataStore) ExpectSubscriptionNotFound() {
	s.mock.SQLMock.ExpectQuery(".* FROM \"subscriptions\"").WillReturnError(gorm.ErrRecordNotFound)
}

func (s *MockDataStore) ExpectSubscriptionError() {
	s.mock.SQLMock.ExpectQuery(".* FROM \"subscriptions\"").WillReturnError(gorm.ErrNotImplemented)
}

func (s *MockDataStore) ExpectChargeError() {
	s.mock.SQLMock.ExpectQuery(".* FROM \"charges\".*").WillReturnError(gorm.ErrInvalidDB)
}

func (s *MockDataStore) ExpectBillableMetricNotFound() {
	s.mock.SQLMock.ExpectQuery(".*").WillReturnError(gorm.ErrRecordNotFound)
}

type ProcessorTestEnv struct {
	EventProcessor *EventProcessor
	Producers      *testProducerService
	FlagStore      *tests.MockFlagStore
	CacheStore     *tests.MockCacheStore
	DataStore      DataStore
	Cleanup        func()
}

func setupProcessorTestEnv(t *testing.T, useCache bool) *ProcessorTestEnv {
	var chargeCache models.Cacher
	var memCache *cache.Cache
	var apiStore *models.ApiStore
	var dataStore DataStore
	var cleanup func()

	testProducers := setupProducers()
	chargeCache = &tests.MockCacheStore{}
	flagStore := tests.MockFlagStore{}
	flagger := NewSubscriptionRefreshService(&flagStore)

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

	processor := NewEventProcessor(
		NewEventEnrichmentService(apiStore, memCache),
		testProducers.producerService,
		flagger,
		NewAttributionValuesService(testProducers.attributionValuesProducer),
	)

	return &ProcessorTestEnv{
		EventProcessor: processor,
		Producers:      testProducers,
		FlagStore:      &flagStore,
		CacheStore:     chargeCache.(*tests.MockCacheStore),
		DataStore:      dataStore,
		Cleanup:        cleanup,
	}
}

func TestProcessEvent(t *testing.T) {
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
				testEnv := setupProcessorTestEnv(t, mode.useCache)
				defer testEnv.Cleanup()

				testEnv.DataStore.ExpectBillableMetricNotFound()

				event := models.Event{
					OrganizationID:         "1a901a90-1a90-1a90-1a90-1a901a901a90",
					ExternalSubscriptionID: "sub_id",
					Code:                   "api_calls",
					Timestamp:              1741007009,
				}

				result := testEnv.EventProcessor.processEvent(context.Background(), &event, &pipeline.Progress{})
				assert.False(t, result.Success())
				assert.Equal(t, "fetch_billable_metric", result.ErrorCode())
			})
		})

		t.Run("When event source is post processed on API", func(t *testing.T) {
			testEnv := setupProcessorTestEnv(t, mode.useCache)
			defer testEnv.Cleanup()

			event := models.Event{
				OrganizationID:         "1a901a90-1a90-1a90-1a90-1a901a901a90",
				ExternalSubscriptionID: "sub_id",
				Code:                   "api_calls",
				Timestamp:              1741007009,
				Source:                 models.HTTP_RUBY,
				Properties:             map[string]any{"api_requests": "12.0"},
				SourceMetadata:         &models.SourceMetadata{ApiPostProcess: true},
			}

			bm := &models.BillableMetric{
				ID:              "bm123",
				OrganizationID:  event.OrganizationID,
				Code:            event.Code,
				AggregationType: models.AggregationTypeSum,
				FieldName:       "api_requests",
				CreatedAt:       utils.NowNullTime(),
				UpdatedAt:       utils.NowNullTime(),
			}
			testEnv.DataStore.SetBillableMetric(bm)

			sub := &models.Subscription{
				ID:             "sub123",
				OrganizationID: &event.OrganizationID,
				ExternalID:     event.ExternalSubscriptionID,
				PlanID:         "plan123",
				StartedAt:      utils.NewNullTime(time.Unix(1700000000, 0)),
			}
			testEnv.DataStore.SetSubscription(sub)

			charge := &models.Charge{
				ID:               "ch123",
				OrganizationID:   event.OrganizationID,
				PlanID:           "plan123",
				BillableMetricID: bm.ID,
				PayInAdvance:     false,
				UpdatedAt:        utils.NowNullTime(),
			}
			testEnv.DataStore.SetCharge(charge)

			result := testEnv.EventProcessor.processEvent(context.Background(), &event, &pipeline.Progress{})

			assert.True(t, result.Success())
			assert.Equal(t, "12.0", *result.Value().Value)
			assert.Equal(t, "sum", result.Value().AggregationType)
			assert.Equal(t, "sub123", result.Value().SubscriptionID)

			assert.Equal(t, 1, testEnv.Producers.enrichedProducer.ExecutionCount)
			// The event was already post processed on API, no pay in advance production
			assert.Equal(t, 0, testEnv.Producers.inAdvanceProducer.ExecutionCount)
		})

		t.Run("When event carries attribution labels", func(t *testing.T) {
			testEnv := setupProcessorTestEnv(t, mode.useCache)
			defer testEnv.Cleanup()

			orgID := "1a901a90-1a90-1a90-1a90-1a901a901a90"

			event := models.Event{
				OrganizationID:         orgID,
				ExternalSubscriptionID: "sub_id",
				Code:                   "api_calls",
				Timestamp:              1741007009,
				Source:                 models.HTTP_RUBY,
				Properties:             map[string]any{"api_requests": "12.0", "user_id": "alice"},
				SourceMetadata:         &models.SourceMetadata{ApiPostProcess: true},
			}

			testEnv.DataStore.SetBillableMetric(&models.BillableMetric{
				ID:                       "bm123",
				OrganizationID:           orgID,
				Code:                     event.Code,
				AggregationType:          models.AggregationTypeSum,
				FieldName:                "api_requests",
				HasUsageAttributionTypes: true,
				CreatedAt:                utils.NowNullTime(),
				UpdatedAt:                utils.NowNullTime(),
			})
			testEnv.DataStore.SetSubscription(&models.Subscription{
				ID:             "sub123",
				OrganizationID: &orgID,
				ExternalID:     event.ExternalSubscriptionID,
				PlanID:         "plan123",
				StartedAt:      utils.NewNullTime(time.Unix(1700000000, 0)),
			})
			testEnv.DataStore.SetUsageAttributionTypes(
				&models.UsageAttributionType{Code: "user", AttributionKeys: utils.StringArray{"user_id"}},
			)

			result := testEnv.EventProcessor.processEvent(context.Background(), &event, &pipeline.Progress{})
			require.True(t, result.Success())

			assert.Equal(t, 1, testEnv.Producers.enrichedProducer.ExecutionCount)

			// The in memory cache stamps no labels, so nothing is reported.
			if mode.useCache {
				assert.Equal(t, 0, testEnv.Producers.attributionValuesProducer.Executions())
				return
			}

			// The values are reported from a goroutine, outside the event's errgroup.
			assert.Eventually(t, func() bool {
				return testEnv.Producers.attributionValuesProducer.Executions() == 1
			}, time.Second, 10*time.Millisecond)
			assert.Equal(t, []byte(orgID+"-sub123"), testEnv.Producers.attributionValuesProducer.Key)
			assert.JSONEq(
				t,
				`{"organization_id":"`+orgID+`","subscription_id":"sub123","attribution_labels":{"user":"alice"},"timestamp":1741007009}`,
				string(testEnv.Producers.attributionValuesProducer.Value),
			)
		})

		t.Run("When event source is not post process on API when timestamp is invalid", func(t *testing.T) {
			testEnv := setupProcessorTestEnv(t, mode.useCache)
			defer testEnv.Cleanup()

			event := models.Event{
				OrganizationID:         "1a901a90-1a90-1a90-1a90-1a901a901a90",
				ExternalSubscriptionID: "sub_id",
				Code:                   "api_calls",
				Timestamp:              "2025-03-06 12:00:00",
				Source:                 "SQS",
			}

			bm := models.BillableMetric{
				ID:              "bm123",
				OrganizationID:  event.OrganizationID,
				Code:            event.Code,
				AggregationType: models.AggregationTypeWeightedSum,
				FieldName:       "api_requests",
				Expression:      "",
				CreatedAt:       utils.NowNullTime(),
				UpdatedAt:       utils.NowNullTime(),
			}
			testEnv.DataStore.SetBillableMetric(&bm)

			ctx := context.Background()
			result := testEnv.EventProcessor.processEvent(ctx, &event, &pipeline.Progress{})
			assert.False(t, result.Success())
			assert.Contains(t, result.ErrorMsg(), "unsupported timestamp \"2025-03-06 12:00:00\": not a Unix timestamp")
			assert.Contains(t, result.ErrorMsg(), "or RFC3339")
			assert.Equal(t, "build_enriched_event", result.ErrorCode())
			assert.Equal(t, "Error while converting event to enriched event", result.ErrorMessage())
		})

		t.Run("When event source is not post process on API when no subscriptions are found", func(t *testing.T) {
			testEnv := setupProcessorTestEnv(t, mode.useCache)
			defer testEnv.Cleanup()

			event := models.Event{
				OrganizationID:         "1a901a90-1a90-1a90-1a90-1a901a901a90",
				ExternalSubscriptionID: "sub_id",
				Code:                   "api_calls",
				Timestamp:              1741007009,
				Source:                 "SQS",
			}

			bm := models.BillableMetric{
				ID:              "bm123",
				OrganizationID:  event.OrganizationID,
				Code:            event.Code,
				AggregationType: models.AggregationTypeWeightedSum,
				FieldName:       "api_requests",
				Expression:      "",
				CreatedAt:       utils.NowNullTime(),
				UpdatedAt:       utils.NowNullTime(),
			}
			testEnv.DataStore.SetBillableMetric(&bm)
			testEnv.DataStore.ExpectSubscriptionNotFound()

			result := testEnv.EventProcessor.processEvent(context.Background(), &event, &pipeline.Progress{})
			assert.True(t, result.Success())
		})

		t.Run("When event source is not post process on API when expression failed to evaluate", func(t *testing.T) {
			testEnv := setupProcessorTestEnv(t, mode.useCache)
			defer testEnv.Cleanup()

			event := models.Event{
				OrganizationID:         "1a901a90-1a90-1a90-1a90-1a901a901a90",
				ExternalSubscriptionID: "sub_id",
				Code:                   "api_calls",
				Timestamp:              "1741007009.123",
				Source:                 "SQS",
			}

			bm := models.BillableMetric{
				ID:              "bm123",
				OrganizationID:  event.OrganizationID,
				Code:            event.Code,
				AggregationType: models.AggregationTypeWeightedSum,
				FieldName:       "api_requests",
				Expression:      "round(event.properties.value)",
				CreatedAt:       utils.NowNullTime(),
				UpdatedAt:       utils.NowNullTime(),
			}
			testEnv.DataStore.SetBillableMetric(&bm)

			sub := models.Subscription{
				ID:             "sub123",
				OrganizationID: &event.OrganizationID,
				ExternalID:     event.ExternalSubscriptionID,
				StartedAt:      utils.NewNullTime(time.Unix(1700000000, 0)),
			}
			testEnv.DataStore.SetSubscription(&sub)

			ctx := context.Background()
			result := testEnv.EventProcessor.processEvent(ctx, &event, &pipeline.Progress{})
			assert.False(t, result.Success())
			assert.Contains(t, result.ErrorMsg(), "failed to evaluate expr: round(event.properties.value)")
			assert.Equal(t, "evaluate_expression", result.ErrorCode())
			assert.Equal(t, "Error evaluating custom expression", result.ErrorMessage())
		})

		t.Run("When event source is not post process on API and events belongs to an in advance charge", func(t *testing.T) {
			testEnv := setupProcessorTestEnv(t, mode.useCache)
			defer testEnv.Cleanup()

			properties := map[string]any{
				"value": "12.12",
			}

			event := models.Event{
				OrganizationID:         "1a901a90-1a90-1a90-1a90-1a901a901a90",
				ExternalSubscriptionID: "sub_id",
				Code:                   "api_calls",
				Timestamp:              1741007009.0,
				Properties:             properties,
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

			sub := &models.Subscription{
				ID:             "sub123",
				OrganizationID: &event.OrganizationID,
				ExternalID:     event.ExternalSubscriptionID,
				PlanID:         "plan_id",
				StartedAt:      utils.NewNullTime(time.Unix(1700000000, 0)),
			}
			testEnv.DataStore.SetSubscription(sub)

			charge := &models.Charge{
				ID:               "ch123",
				OrganizationID:   event.OrganizationID,
				PlanID:           "plan_id",
				BillableMetricID: bm.ID,
				UpdatedAt:        utils.NowNullTime(),
				PayInAdvance:     true,
			}
			testEnv.DataStore.SetCharge(charge)

			result := testEnv.EventProcessor.processEvent(context.Background(), &event, &pipeline.Progress{})
			assert.True(t, result.Success())
			assert.Equal(t, "12", *result.Value().Value)

			assert.Equal(t, 1, testEnv.Producers.inAdvanceProducer.ExecutionCount)
			assert.Equal(t, 1, testEnv.Producers.enrichedProducer.ExecutionCount)

			assert.Equal(t, 1, testEnv.FlagStore.ExecutionCount)
		})

		t.Run("When event source is not post processed on API and no charge is charged in advance", func(t *testing.T) {
			testEnv := setupProcessorTestEnv(t, true)
			defer testEnv.Cleanup()

			properties := map[string]any{
				"api_requests": "12.0",
			}

			event := models.Event{
				OrganizationID:         "1a901a90-1a90-1a90-1a90-1a901a901a90",
				ExternalSubscriptionID: "sub_id",
				Code:                   "api_calls",
				Timestamp:              1741007009,
				Properties:             properties,
				Source:                 "SQS",
			}

			bm := models.BillableMetric{
				ID:              "bm123",
				OrganizationID:  event.OrganizationID,
				Code:            event.Code,
				AggregationType: models.AggregationTypeSum,
				FieldName:       "api_requests",
				Expression:      "",
				CreatedAt:       utils.NowNullTime(),
				UpdatedAt:       utils.NowNullTime(),
			}
			testEnv.DataStore.SetBillableMetric(&bm)

			sub := models.Subscription{
				ID:             "sub123",
				OrganizationID: &event.OrganizationID,
				ExternalID:     event.ExternalSubscriptionID,
				PlanID:         "plan123",
				StartedAt:      utils.NewNullTime(time.Unix(1700000000, 0)),
			}
			testEnv.DataStore.SetSubscription(&sub)

			result := testEnv.EventProcessor.processEvent(context.Background(), &event, &pipeline.Progress{})
			assert.True(t, result.Success())
			assert.Equal(t, "12.0", *result.Value().Value)
			assert.Equal(t, "sum", result.Value().AggregationType)
			assert.Equal(t, "sub123", result.Value().SubscriptionID)
			assert.Equal(t, "plan123", result.Value().PlanID)

			assert.Equal(t, 1, testEnv.Producers.enrichedProducer.ExecutionCount)
			assert.Equal(t, 0, testEnv.Producers.inAdvanceProducer.ExecutionCount)
		})

	}
}

// setupStepsTestEnv runs the processor on the database, which answers each lookup in order,
// and registers the lookups of one attempt on an event charged in advance.
func setupStepsTestEnv(t *testing.T) (*ProcessorTestEnv, *MockDataStore, models.Event) {
	testEnv := setupProcessorTestEnv(t, false)
	store := testEnv.DataStore.(*MockDataStore)

	event := models.Event{
		IngestedAt:             utils.CustomTime(time.Now().UTC()),
		OrganizationID:         "1a901a90-1a90-1a90-1a90-1a901a901a90",
		ExternalSubscriptionID: "sub_id",
		TransactionID:          "tx_1",
		Code:                   "api_calls",
		Timestamp:              1741007009,
		Properties:             map[string]any{"api_requests": "12.0"},
		Source:                 "SQS",
	}

	return testEnv, store, event
}

func expectEnrichmentLookups(store *MockDataStore, event models.Event) {
	store.SetBillableMetric(&models.BillableMetric{
		ID:              "bm123",
		OrganizationID:  event.OrganizationID,
		Code:            event.Code,
		AggregationType: models.AggregationTypeSum,
		FieldName:       "api_requests",
		CreatedAt:       utils.NowNullTime(),
		UpdatedAt:       utils.NowNullTime(),
	})
	store.SetSubscription(&models.Subscription{
		ID:             "sub123",
		OrganizationID: &event.OrganizationID,
		ExternalID:     event.ExternalSubscriptionID,
		PlanID:         "plan123",
		StartedAt:      utils.NewNullTime(time.Unix(1700000000, 0)),
	})
}

func expectPayInAdvanceCharge(store *MockDataStore, event models.Event) {
	store.SetCharge(&models.Charge{
		ID:               "ch123",
		OrganizationID:   event.OrganizationID,
		PlanID:           "plan123",
		BillableMetricID: "bm123",
		PayInAdvance:     true,
		UpdatedAt:        utils.NowNullTime(),
	})
}

func TestProcessEventSteps(t *testing.T) {
	t.Run("produces nothing when the pay in advance lookup fails", func(t *testing.T) {
		testEnv, store, event := setupStepsTestEnv(t)
		defer testEnv.Cleanup()

		expectEnrichmentLookups(store, event)
		store.ExpectChargeError()

		result := testEnv.EventProcessor.processEvent(context.Background(), &event, &pipeline.Progress{})

		assert.False(t, result.Success())
		assert.True(t, result.IsRetryable())
		assert.Equal(t, "fetch_pay_in_advance_charge", result.ErrorCode())
		assert.Equal(t, 0, testEnv.Producers.enrichedProducer.ExecutionCount)
		assert.Equal(t, 0, testEnv.Producers.inAdvanceProducer.ExecutionCount)
		assert.Equal(t, 0, testEnv.FlagStore.ExecutionCount)
	})

	t.Run("runs only the flag again when the flag failed", func(t *testing.T) {
		testEnv, store, event := setupStepsTestEnv(t)
		defer testEnv.Cleanup()

		progress := &pipeline.Progress{}

		expectEnrichmentLookups(store, event)
		expectPayInAdvanceCharge(store, event)
		testEnv.FlagStore.ReturnedError = errors.New("redis unavailable")

		result := testEnv.EventProcessor.processEvent(context.Background(), &event, progress)

		assert.False(t, result.Success())
		assert.True(t, result.IsRetryable())
		assert.Equal(t, "flag_subscription_refresh", result.ErrorCode())

		// No lookup is expected, as an unexpected query fails the result: the enriched event is
		// reused and the charged in advance event is already produced.
		testEnv.FlagStore.ReturnedError = nil

		result = testEnv.EventProcessor.processEvent(context.Background(), &event, progress)

		require.True(t, result.Success())
		assert.Equal(t, 1, testEnv.Producers.enrichedProducer.ExecutionCount)
		assert.Equal(t, 1, testEnv.Producers.inAdvanceProducer.ExecutionCount)
		assert.Equal(t, 2, testEnv.FlagStore.ExecutionCount)
	})

	t.Run("does not look the pay in advance charge up again once none was found", func(t *testing.T) {
		testEnv, store, event := setupStepsTestEnv(t)
		defer testEnv.Cleanup()

		progress := &pipeline.Progress{}

		expectEnrichmentLookups(store, event)
		store.SetCharge(&models.Charge{ID: "ch123", PayInAdvance: false})
		testEnv.FlagStore.ReturnedError = errors.New("redis unavailable")

		result := testEnv.EventProcessor.processEvent(context.Background(), &event, progress)
		require.False(t, result.Success())

		// No lookup is expected, as an unexpected query fails the result.
		testEnv.FlagStore.ReturnedError = nil

		result = testEnv.EventProcessor.processEvent(context.Background(), &event, progress)

		require.True(t, result.Success())
		assert.Equal(t, 1, testEnv.Producers.enrichedProducer.ExecutionCount)
		assert.Equal(t, 0, testEnv.Producers.inAdvanceProducer.ExecutionCount)
		assert.Equal(t, 2, testEnv.FlagStore.ExecutionCount)
	})

	t.Run("stops when the enriched event is not produced", func(t *testing.T) {
		testEnv, store, event := setupStepsTestEnv(t)
		defer testEnv.Cleanup()

		expectEnrichmentLookups(store, event)
		expectPayInAdvanceCharge(store, event)
		testEnv.Producers.enrichedProducer.Fail = true

		result := testEnv.EventProcessor.processEvent(context.Background(), &event, &pipeline.Progress{})

		assert.False(t, result.Success())
		assert.False(t, result.IsRetryable())
		assert.Equal(t, "produce_enriched_event", result.ErrorCode())
		assert.Equal(t, 0, testEnv.Producers.inAdvanceProducer.ExecutionCount)
		assert.Equal(t, 0, testEnv.FlagStore.ExecutionCount)
		assert.Equal(t, 0, testEnv.Producers.deadLetterProducer.ExecutionCount)
	})

	t.Run("flags the subscription when the charged in advance event is not produced", func(t *testing.T) {
		testEnv, store, event := setupStepsTestEnv(t)
		defer testEnv.Cleanup()

		expectEnrichmentLookups(store, event)
		expectPayInAdvanceCharge(store, event)
		testEnv.Producers.inAdvanceProducer.Fail = true

		result := testEnv.EventProcessor.processEvent(context.Background(), &event, &pipeline.Progress{})

		assert.False(t, result.Success())
		assert.False(t, result.IsRetryable())
		assert.Equal(t, "produce_charged_in_advance_event", result.ErrorCode())
		assert.Equal(t, 1, testEnv.Producers.enrichedProducer.ExecutionCount)
		assert.Equal(t, 1, testEnv.FlagStore.ExecutionCount)
	})

	t.Run("retries the flag before reporting the charged in advance event that is not produced", func(t *testing.T) {
		testEnv, store, event := setupStepsTestEnv(t)
		defer testEnv.Cleanup()

		progress := &pipeline.Progress{}

		expectEnrichmentLookups(store, event)
		expectPayInAdvanceCharge(store, event)
		testEnv.Producers.inAdvanceProducer.Fail = true
		testEnv.FlagStore.ReturnedError = errors.New("redis unavailable")

		result := testEnv.EventProcessor.processEvent(context.Background(), &event, progress)

		assert.True(t, result.IsRetryable())
		assert.Equal(t, "flag_subscription_refresh", result.ErrorCode())

		// The enriched event is reused: only the pay in advance charge is looked up again.
		expectPayInAdvanceCharge(store, event)
		testEnv.FlagStore.ReturnedError = nil

		result = testEnv.EventProcessor.processEvent(context.Background(), &event, progress)

		assert.False(t, result.IsRetryable())
		assert.Equal(t, "produce_charged_in_advance_event", result.ErrorCode())
		assert.Equal(t, 1, testEnv.Producers.enrichedProducer.ExecutionCount)
		assert.Equal(t, 2, testEnv.Producers.inAdvanceProducer.ExecutionCount)
		assert.Equal(t, 2, testEnv.FlagStore.ExecutionCount)
	})
}

func TestProcessEventStampsBothProducedPayloads(t *testing.T) {
	testEnv, store, event := setupStepsTestEnv(t)
	defer testEnv.Cleanup()

	customerID := "2b902b90-2b90-2b90-2b90-2b902b902b90"
	walletCode := "wallet_a"

	store.SetBillableMetric(&models.BillableMetric{
		ID:                       "bm123",
		OrganizationID:           event.OrganizationID,
		Code:                     event.Code,
		AggregationType:          models.AggregationTypeSum,
		FieldName:                "api_requests",
		HasTopPrioWalletStamping: true,
		CreatedAt:                utils.NowNullTime(),
		UpdatedAt:                utils.NowNullTime(),
	})
	store.SetSubscription(&models.Subscription{
		ID:             "sub123",
		OrganizationID: &event.OrganizationID,
		CustomerID:     customerID,
		ExternalID:     event.ExternalSubscriptionID,
		PlanID:         "plan123",
		StartedAt:      utils.NewNullTime(time.Unix(1700000000, 0)),
	})
	store.SetWalletStamp(customerID, time.Unix(1741007009, 0).UTC(), &walletCode)
	expectPayInAdvanceCharge(store, event)

	result := testEnv.EventProcessor.processEvent(context.Background(), &event, &pipeline.Progress{})

	require.True(t, result.Success())
	require.Equal(t, 1, testEnv.Producers.enrichedProducer.ExecutionCount)
	require.Equal(t, 1, testEnv.Producers.inAdvanceProducer.ExecutionCount)

	for name, payload := range map[string][]byte{
		"enriched":           testEnv.Producers.enrichedProducer.Value,
		"charged in advance": testEnv.Producers.inAdvanceProducer.Value,
	} {
		var produced struct {
			Properties map[string]any `json:"properties"`
		}
		require.NoError(t, json.Unmarshal(payload, &produced), name)
		assert.Equal(t, "wallet_a", produced.Properties["target_wallet_code"], name)
		assert.Equal(t, "12.0", produced.Properties["api_requests"], name)
	}
}

func TestProcessEventsWhenTheEnrichedEventIsNotProduced(t *testing.T) {
	testEnv, store, event := setupStepsTestEnv(t)
	defer testEnv.Cleanup()

	expectEnrichmentLookups(store, event)
	expectPayInAdvanceCharge(store, event)
	testEnv.Producers.enrichedProducer.Fail = true

	data, err := json.Marshal(event)
	require.NoError(t, err)
	records := []*kgo.Record{{Value: data, Offset: 1}}

	pending := testEnv.EventProcessor.NewBatch(records, time.Hour).Process(context.Background())

	// The record goes to the dead letter queue once, and is not retried.
	assert.Equal(t, 0, pending.Count)
	assert.Equal(t, 1, testEnv.Producers.deadLetterProducer.ExecutionCount)

	var deadLetter map[string]any
	require.NoError(t, json.Unmarshal(testEnv.Producers.deadLetterProducer.Value, &deadLetter))
	assert.Equal(t, "produce_enriched_event", deadLetter["error_code"])
}
