package events_processor

import (
	"maps"
	"strings"
	"time"

	"github.com/getlago/lago/events-processor/cache"
	"github.com/getlago/lago/events-processor/models"
	"github.com/getlago/lago/events-processor/processors/pipeline"
	"github.com/getlago/lago/events-processor/utils"
)

type EventEnrichmentService struct {
	apiStore *models.ApiStore
	memCache *cache.Cache
}

func NewEventEnrichmentService(apiStore *models.ApiStore, memCache *cache.Cache) *EventEnrichmentService {
	return &EventEnrichmentService{
		apiStore: apiStore,
		memCache: memCache,
	}
}

func (s *EventEnrichmentService) EnrichEvent(event *models.Event) utils.Result[*models.EnrichedEvent] {
	// Labels come from the properties as sent, before a custom expression overwrites the metric field.
	attributionProperties := maps.Clone(event.Properties)

	enrichedEventResult := pipeline.NewBillableMetricEnricher(s.apiStore, s.memCache).Enrich(event)
	if enrichedEventResult.Failure() {
		return enrichedEventResult
	}
	enrichedEvent := enrichedEventResult.Value()
	bm := enrichedEvent.BillableMetric

	subResult := s.fetchSubscription(event, enrichedEvent.Time)

	// For recurring billable metrics, if no subscription is active at the event
	// timestamp, fall back on the currently active subscription rather than failing.
	if subResult.Failure() && !subResult.IsCapturable() && bm != nil && bm.Recurring {
		subResult = s.fetchSubscription(event, time.Now())
	}

	if subResult.Failure() {
		if subResult.IsCapturable() {
			return failedResult(subResult, "fetch_subscription", "Error fetching subscription")
		}

		subResult = utils.SuccessResult[*models.Subscription](nil)
	}

	sub := subResult.Value()
	if sub != nil {
		enrichSubResult := s.enrichWithSubscription(enrichedEvent, sub)
		if enrichSubResult.Failure() {
			return enrichSubResult
		}

		stampResult := s.enrichWithWalletStamp(enrichedEvent, sub)
		if stampResult.Failure() {
			return failedResult(stampResult, "fetch_wallet_stamp", "Error fetching wallet stamp")
		}
	}

	labelsResult := s.enrichWithAttributionLabels(enrichedEvent, attributionProperties)
	if labelsResult.Failure() {
		return failedResult(labelsResult, "fetch_usage_attribution_types", "Error fetching usage attribution types")
	}

	return utils.SuccessResult(enrichedEvent)
}

// HasPayInAdvanceCharge reports whether the event's plan charges the billable metric in advance.
func (s *EventEnrichmentService) HasPayInAdvanceCharge(enrichedEvent *models.EnrichedEvent) utils.Result[bool] {
	if enrichedEvent.BillableMetric == nil || enrichedEvent.PlanID == "" {
		return utils.SuccessResult(false)
	}

	if s.memCache != nil {
		return s.memCache.HasPayInAdvanceCharge(enrichedEvent.OrganizationID, enrichedEvent.PlanID, enrichedEvent.BillableMetric.ID)
	}

	return s.apiStore.HasPayInAdvanceCharge(enrichedEvent.OrganizationID, enrichedEvent.PlanID, enrichedEvent.BillableMetric.ID)
}

func (s *EventEnrichmentService) fetchSubscription(event *models.Event, timestamp time.Time) utils.Result[*models.Subscription] {
	if s.memCache != nil {
		return s.memCache.SearchSubscriptions(event.OrganizationID, event.ExternalSubscriptionID, timestamp)
	}
	return s.apiStore.FetchSubscription(event.OrganizationID, event.ExternalSubscriptionID, timestamp)
}

// enrichWithAttributionLabels stamps the account tree labels of the event. The billable metric tells
// whether the organization has usage attribution types, so organizations without them skip the lookup.
// Events processed with the deprecated in memory cache, which runs without the database, get no labels.
func (s *EventEnrichmentService) enrichWithAttributionLabels(enrichedEvent *models.EnrichedEvent, properties map[string]any) utils.Result[bool] {
	if s.apiStore == nil || enrichedEvent.BillableMetric == nil || !enrichedEvent.BillableMetric.HasUsageAttributionTypes {
		return utils.SuccessResult(false)
	}

	// A failed lookup is retried like the other enrichment lookups, so the event is not produced without its labels.
	typesResult := s.apiStore.FetchUsageAttributionTypes(enrichedEvent.OrganizationID)
	if typesResult.Failure() {
		return utils.FailedBoolResult(typesResult.Error())
	}

	enrichedEvent.AttributionLabels = models.BuildAttributionLabels(typesResult.Value(), properties)
	return utils.SuccessResult(true)
}

// enrichWithWalletStamp sets the target wallet code of an event sent without one, from the customer's
// stamp history at the event timestamp. It runs only for organizations that have wallet stamp rows (the
// feature flag is not read, so a flag turned off keeps the history's codes), and not with the deprecated in memory cache, which runs without the database.
func (s *EventEnrichmentService) enrichWithWalletStamp(enrichedEvent *models.EnrichedEvent, sub *models.Subscription) utils.Result[bool] {
	if s.apiStore == nil || enrichedEvent.BillableMetric == nil || !enrichedEvent.BillableMetric.HasWalletStamps {
		return utils.SuccessResult(false)
	}

	if sub.CustomerID == "" || hasTargetWalletCode(enrichedEvent.Properties) {
		return utils.SuccessResult(false)
	}

	// A failed lookup is retried like the other enrichment lookups, so the event is not produced unstamped.
	stampResult := s.apiStore.FetchWalletStamp(sub.CustomerID, enrichedEvent.Time)
	if stampResult.Failure() {
		return utils.FailedBoolResult(stampResult.Error())
	}

	walletCode := stampResult.Value()
	if walletCode == nil {
		return utils.SuccessResult(false)
	}

	// The properties map is the raw event's: copy it so the stamp does not reach the dead letter topic.
	properties := make(map[string]any, len(enrichedEvent.Properties)+1)
	maps.Copy(properties, enrichedEvent.Properties)
	properties[models.TargetWalletCodeProperty] = *walletCode
	enrichedEvent.Properties = properties

	return utils.SuccessResult(true)
}

func hasTargetWalletCode(properties map[string]any) bool {
	switch code := properties[models.TargetWalletCodeProperty].(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(code) != ""
	default:
		return true
	}
}

func (s *EventEnrichmentService) enrichWithSubscription(enrichedEvent *models.EnrichedEvent, sub *models.Subscription) utils.Result[*models.EnrichedEvent] {
	enrichedEvent.Subscription = sub
	enrichedEvent.SubscriptionID = sub.ID
	enrichedEvent.PlanID = sub.PlanID

	return utils.SuccessResult(enrichedEvent)
}
