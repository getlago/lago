package models

import (
	"time"

	"github.com/getlago/lago/events-processor/utils"
)

const TargetWalletCodeProperty = "target_wallet_code"

type walletStamp struct {
	WalletCode *string `gorm:"->"`
}

// FetchWalletStamp returns the wallet code of the customer's latest stamp in effect at the timestamp,
// compared at millisecond precision as RisingWave does. A nil code means no stamp applies: no row
// in effect, or a row in effect without a wallet.
func (store *ApiStore) FetchWalletStamp(customerID string, timestamp time.Time) utils.Result[*string] {
	var stamps []walletStamp

	result := store.db.Connection.
		Table("wallet_stamps").
		Select("wallet_code").
		Where("customer_id = ? AND effective_from <= ?::timestamp", customerID, timestamp.UTC().Truncate(time.Millisecond)).
		Order("effective_from DESC, created_at DESC, id DESC").
		Limit(1).
		Find(&stamps)
	if result.Error != nil {
		return utils.FailedResult[*string](result.Error)
	}

	if len(stamps) == 0 {
		return utils.SuccessResult[*string](nil)
	}

	return utils.SuccessResult(stamps[0].WalletCode)
}
