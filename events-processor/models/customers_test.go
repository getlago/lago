package models

import (
	"database/sql/driver"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

var fetchTopWalletCodeQuery = regexp.QuoteMeta(`
	SELECT wallets.code
	FROM customers
	JOIN wallets ON wallets.customer_id = customers.id AND wallets.code = customers.top_wallet_code
	WHERE customers.id = $1
	AND wallets.status = 0
	AND (wallets.expiration_at IS NULL OR wallets.expiration_at > $2)
	LIMIT 1`)

// aboutNowUTC also checks the zone: expiration_at holds UTC without a time zone.
type aboutNowUTC struct{}

func (aboutNowUTC) Match(value driver.Value) bool {
	at, ok := value.(time.Time)
	return ok && at.Location() == time.UTC && time.Since(at).Abs() < time.Minute
}

func TestFetchTopWalletCode(t *testing.T) {
	customerID := "1a901a90-1a90-1a90-1a90-1a901a901a91"
	walletCode := "wallet_a"

	cases := []struct {
		name     string
		rows     *sqlmock.Rows
		expected *string
	}{
		{"returns the customer's code", sqlmock.NewRows([]string{"code"}).AddRow(walletCode), &walletCode},
		{"returns nil when no usable wallet has the customer's code", sqlmock.NewRows([]string{"code"}), nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, mock, cleanup := setupApiStore(t)
			defer cleanup()

			mock.ExpectQuery(fetchTopWalletCodeQuery).WithArgs(customerID, aboutNowUTC{}).WillReturnRows(tc.rows)

			result := store.FetchTopWalletCode(customerID)

			require.True(t, result.Success())
			assert.Equal(t, tc.expected, result.Value())
		})
	}

	t.Run("fails with a retryable error when the query fails", func(t *testing.T) {
		store, mock, cleanup := setupApiStore(t)
		defer cleanup()

		mock.ExpectQuery(fetchTopWalletCodeQuery).WithArgs(customerID, aboutNowUTC{}).WillReturnError(gorm.ErrInvalidDB)

		result := store.FetchTopWalletCode(customerID)

		require.True(t, result.Failure())
		assert.True(t, result.IsRetryable())
	})
}
