package product_processor

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/getlago/lago/events-processor/models"
)

// ContractRefreshService adds the contract of an event to the contract_refreshed_v1
// sorted set, which the API reads to evaluate the alerts of the contract.
type ContractRefreshService struct {
	flagStore models.Flagger
}

// NewContractRefreshService takes a nil flagStore when the Redis store is not
// configured: the pipeline then flags no contract.
func NewContractRefreshService(flagStore models.Flagger) *ContractRefreshService {
	return &ContractRefreshService{
		flagStore: flagStore,
	}
}

// FlagContractRefresh flags the organization and external contract id of the event.
// A failure is only logged: it must not fail an event that was already handed to the
// producer, and the next event of the contract flags it again.
func (s *ContractRefreshService) FlagContractRefresh(ctx context.Context, event *models.ProductEnrichedEvent) {
	if s.flagStore == nil {
		return
	}

	err := s.flagStore.Flag(ctx, fmt.Sprintf("%s:%s", event.OrganizationID, event.ExternalContractID))
	if err != nil {
		slog.Error(
			"Error flagging contract refresh",
			slog.String("organization_id", event.OrganizationID),
			slog.String("external_contract_id", event.ExternalContractID),
			slog.String("error", err.Error()),
		)
	}
}
