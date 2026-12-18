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

var fetchTopWalletCodeQuery = regexp.QuoteMeta("SELECT wallets.code FROM wallets WHERE wallets.customer_id = $1")

// aboutNowUTC also checks the zone: expiration_at holds UTC without a time zone.
type aboutNowUTC struct{}

func (aboutNowUTC) Match(value driver.Value) bool {
	at, ok := value.(time.Time)
	return ok && at.Location() == time.UTC && time.Since(at).Abs() < time.Minute
}

func TestFetchTopWalletCode(t *testing.T) {
	sub := &Subscription{CustomerID: "1a901a90-1a90-1a90-1a90-1a901a901a91", PlanID: "1a901a90-1a90-1a90-1a90-1a901a901a93"}
	billableMetricID := "1a901a90-1a90-1a90-1a90-1a901a901a92"
	walletCode := "wallet_a"

	cases := []struct {
		name     string
		rows     *sqlmock.Rows
		expected *string
	}{
		{"returns the wallet's code", sqlmock.NewRows([]string{"code"}).AddRow(walletCode), &walletCode},
		{"returns nil when no wallet can pay", sqlmock.NewRows([]string{"code"}), nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, mock, cleanup := setupApiStore(t)
			defer cleanup()

			mock.ExpectQuery(fetchTopWalletCodeQuery).WithArgs(sub.CustomerID, sub.PlanID, aboutNowUTC{}, billableMetricID).WillReturnRows(tc.rows)

			result := store.FetchTopWalletCode(sub, billableMetricID)

			require.True(t, result.Success())
			assert.Equal(t, tc.expected, result.Value())
		})
	}

	t.Run("fails with a retryable error when the query fails", func(t *testing.T) {
		store, mock, cleanup := setupApiStore(t)
		defer cleanup()

		mock.ExpectQuery(fetchTopWalletCodeQuery).WithArgs(sub.CustomerID, sub.PlanID, aboutNowUTC{}, billableMetricID).WillReturnError(gorm.ErrInvalidDB)

		result := store.FetchTopWalletCode(sub, billableMetricID)

		require.True(t, result.Failure())
		assert.True(t, result.IsRetryable())
	})
}
