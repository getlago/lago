package models

import (
	"time"

	"github.com/getlago/lago/events-processor/utils"
)

// topWalletCodeQuery repeats how the API picks the wallets that pay for a fee, in the order of
// Wallet.in_application_order: a wallet without limits pays for everything, a limited one for its fee types and
// its billable metrics, and only in the currency of the plan. Status 0 is active. The API keeps an expired wallet
// active until it is invoiced.
// A spec of lago-api runs a copy of this query (spec/models/wallet_spec.rb): change both together.
const topWalletCodeQuery = `SELECT wallets.code
FROM wallets
WHERE wallets.customer_id = ?
	AND wallets.balance_currency = (SELECT plans.amount_currency FROM plans WHERE plans.id = ?)
	AND wallets.status = 0
	AND wallets.code <> ''
	AND (wallets.expiration_at IS NULL OR wallets.expiration_at > ?)
	AND wallets.balance_cents > 0
	AND wallets.ongoing_balance_cents > 0
	AND (
		'charge' = ANY(wallets.allowed_fee_types)
		OR EXISTS (SELECT 1 FROM wallet_targets WHERE wallet_targets.wallet_id = wallets.id AND wallet_targets.billable_metric_id = ?)
		OR (
			cardinality(wallets.allowed_fee_types) = 0
			AND NOT EXISTS (SELECT 1 FROM wallet_targets WHERE wallet_targets.wallet_id = wallets.id)
		)
	)
ORDER BY wallets.priority, wallets.expiration_at ASC NULLS LAST, wallets.created_at
LIMIT 1`

// FetchTopWalletCode returns the code of the first wallet of the subscription's customer that can pay for new usage
// of the billable metric, or nil when there is none.
func (store *ApiStore) FetchTopWalletCode(sub *Subscription, billableMetricID string) utils.Result[*string] {
	var codes []string

	result := store.db.Connection.Raw(topWalletCodeQuery, sub.CustomerID, sub.PlanID, time.Now().UTC(), billableMetricID).Scan(&codes)
	if result.Error != nil {
		return utils.FailedResult[*string](result.Error)
	}
	if len(codes) == 0 {
		return utils.SuccessResult[*string](nil)
	}

	return utils.SuccessResult(&codes[0])
}
