package models

import (
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

var fetchTopWalletCodeQuery = regexp.QuoteMeta(`SELECT "top_wallet_code" FROM "customers" WHERE id = $1 LIMIT $2`)

func TestFetchTopWalletCode(t *testing.T) {
	customerID := "1a901a90-1a90-1a90-1a90-1a901a901a91"
	walletCode := "wallet_a"

	cases := []struct {
		name     string
		rows     *sqlmock.Rows
		expected *string
	}{
		{"returns the customer's code", sqlmock.NewRows([]string{"top_wallet_code"}).AddRow(walletCode), &walletCode},
		{"returns nil when the customer has no top wallet", sqlmock.NewRows([]string{"top_wallet_code"}).AddRow(nil), nil},
		{"returns nil when the customer is not found", sqlmock.NewRows([]string{"top_wallet_code"}), nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, mock, cleanup := setupApiStore(t)
			defer cleanup()

			mock.ExpectQuery(fetchTopWalletCodeQuery).WithArgs(customerID, 1).WillReturnRows(tc.rows)

			result := store.FetchTopWalletCode(customerID)

			require.True(t, result.Success())
			assert.Equal(t, tc.expected, result.Value())
		})
	}

	t.Run("fails with a retryable error when the query fails", func(t *testing.T) {
		store, mock, cleanup := setupApiStore(t)
		defer cleanup()

		mock.ExpectQuery(fetchTopWalletCodeQuery).WithArgs(customerID, 1).WillReturnError(gorm.ErrInvalidDB)

		result := store.FetchTopWalletCode(customerID)

		require.True(t, result.Failure())
		assert.True(t, result.IsRetryable())
	})
}
