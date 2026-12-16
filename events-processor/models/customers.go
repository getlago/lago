package models

import (
	"time"

	"github.com/getlago/lago/events-processor/utils"
)

// topWalletCodeQuery checks the wallet because the API replaces the code of an expired one only at its next
// wallet refresh. Status 0 is active.
const topWalletCodeQuery = `SELECT wallets.code
FROM customers
JOIN wallets ON wallets.customer_id = customers.id AND wallets.code = customers.top_wallet_code
WHERE customers.id = ?
	AND wallets.status = 0
	AND (wallets.expiration_at IS NULL OR wallets.expiration_at > ?)
LIMIT 1`

// FetchTopWalletCode returns the code of the customer's top wallet, or nil when no wallet can take new usage.
func (store *ApiStore) FetchTopWalletCode(customerID string) utils.Result[*string] {
	var codes []string

	result := store.db.Connection.Raw(topWalletCodeQuery, customerID, time.Now().UTC()).Scan(&codes)
	if result.Error != nil {
		return utils.FailedResult[*string](result.Error)
	}
	if len(codes) == 0 {
		return utils.SuccessResult[*string](nil)
	}

	return utils.SuccessResult(&codes[0])
}
