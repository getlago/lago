package models

import (
	"github.com/getlago/lago/events-processor/utils"
)

type customerTopWallet struct {
	TopWalletCode *string `gorm:"->"`
}

// FetchTopWalletCode returns the code of the customer's top wallet, or nil when no wallet can take new usage.
func (store *ApiStore) FetchTopWalletCode(customerID string) utils.Result[*string] {
	var customer customerTopWallet

	result := store.db.Connection.
		Table("customers").
		Select("top_wallet_code").
		Where("id = ?", customerID).
		Limit(1).
		Find(&customer)
	if result.Error != nil {
		return utils.FailedResult[*string](result.Error)
	}

	return utils.SuccessResult(customer.TopWalletCode)
}
