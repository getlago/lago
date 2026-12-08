package models

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"sort"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var fetchWalletStampQuery = regexp.QuoteMeta(
	`SELECT "wallet_code" FROM "wallet_stamps" WHERE customer_id = $1 AND effective_from <= $2::timestamp ORDER BY effective_from DESC, created_at DESC, id DESC LIMIT $3`,
)

type timeArg struct {
	expected time.Time
}

func (a timeArg) Match(value driver.Value) bool {
	actual, ok := value.(time.Time)
	return ok && actual.Equal(a.expected) && actual.Location() == time.UTC
}

type stampFixtureRow struct {
	ID            string    `json:"id"`
	WalletCode    *string   `json:"wallet_code"`
	EffectiveFrom time.Time `json:"effective_from"`
	CreatedAt     time.Time `json:"created_at"`
}

type stampFixtureCase struct {
	Name           string  `json:"name"`
	EventTimestamp any     `json:"event_timestamp"`
	Expected       *string `json:"expected"`
}

type stampFixtures struct {
	Rows       []stampFixtureRow  `json:"rows"`
	Cases      []stampFixtureCase `json:"cases"`
	NoRowsCase stampFixtureCase   `json:"no_rows_case"`
}

func loadStampFixtures(t *testing.T) stampFixtures {
	t.Helper()

	raw, err := os.ReadFile("testdata/wallet_stamp_parity.json")
	require.NoError(t, err)

	var fixtures stampFixtures
	require.NoError(t, json.Unmarshal(raw, &fixtures))
	return fixtures
}

// pickStamp is what the SQL of FetchWalletStamp computes: the row with the greatest
// (effective_from, created_at, id) among those with effective_from <= ts.
func pickStamp(rows []stampFixtureRow, ts time.Time) (stampFixtureRow, bool) {
	var eligible []stampFixtureRow
	for _, row := range rows {
		if !row.EffectiveFrom.After(ts) {
			eligible = append(eligible, row)
		}
	}
	if len(eligible) == 0 {
		return stampFixtureRow{}, false
	}

	sort.Slice(eligible, func(i, j int) bool {
		a, b := eligible[i], eligible[j]
		if !a.EffectiveFrom.Equal(b.EffectiveFrom) {
			return a.EffectiveFrom.After(b.EffectiveFrom)
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.After(b.CreatedAt)
		}
		return a.ID > b.ID
	})
	return eligible[0], true
}

// There is no Postgres in this package's tests: the ORDER BY and the comparison are asserted on the
// exact SQL, and the rows the mock returns are chosen with the same ordering applied to the shared
// fixtures. The millisecond truncation of the timestamp argument is what runs for real.
func TestFetchWalletStampParity(t *testing.T) {
	fixtures := loadStampFixtures(t)
	customerID := "1a901a90-1a90-1a90-1a90-1a901a901a90"

	cases := append([]stampFixtureCase{}, fixtures.Cases...)

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			store, mock, cleanup := setupApiStore(t)
			defer cleanup()

			event := Event{Timestamp: tc.EventTimestamp}
			enriched := event.ToEnrichedEvent()
			require.True(t, enriched.Success())

			ts := enriched.Value().Time
			msTs := ts.UTC().Truncate(time.Millisecond)

			rows := sqlmock.NewRows([]string{"wallet_code"})
			if picked, ok := pickStamp(fixtures.Rows, msTs); ok {
				rows.AddRow(picked.WalletCode)
			}

			mock.ExpectQuery(fetchWalletStampQuery).
				WithArgs(customerID, timeArg{expected: msTs}, 1).
				WillReturnRows(rows)

			result := store.FetchWalletStamp(customerID, ts)

			require.True(t, result.Success())
			assert.Equal(t, tc.Expected, result.Value())
			assert.NoError(t, mock.ExpectationsWereMet())
		})
	}

	t.Run(fixtures.NoRowsCase.Name, func(t *testing.T) {
		store, mock, cleanup := setupApiStore(t)
		defer cleanup()

		ts := time.Date(2026, 1, 1, 0, 3, 0, 0, time.UTC)
		mock.ExpectQuery(fetchWalletStampQuery).
			WithArgs(customerID, timeArg{expected: ts}, 1).
			WillReturnRows(sqlmock.NewRows([]string{"wallet_code"}))

		result := store.FetchWalletStamp(customerID, ts)

		require.True(t, result.Success())
		assert.Nil(t, result.Value())
	})
}

func TestFetchWalletStamp(t *testing.T) {
	customerID := "1a901a90-1a90-1a90-1a90-1a901a901a90"

	t.Run("should truncate the timestamp to milliseconds in UTC", func(t *testing.T) {
		store, mock, cleanup := setupApiStore(t)
		defer cleanup()

		paris := time.FixedZone("CET", 3600)
		ts := time.Date(2026, 1, 1, 1, 1, 59, 999_900_000, paris)

		mock.ExpectQuery(fetchWalletStampQuery).
			WithArgs(customerID, timeArg{expected: time.Date(2026, 1, 1, 0, 1, 59, 999_000_000, time.UTC)}, 1).
			WillReturnRows(sqlmock.NewRows([]string{"wallet_code"}).AddRow("wallet_a"))

		result := store.FetchWalletStamp(customerID, ts)

		require.True(t, result.Success())
		require.NotNil(t, result.Value())
		assert.Equal(t, "wallet_a", *result.Value())
	})

	t.Run("should return no code for a row in effect without a wallet", func(t *testing.T) {
		store, mock, cleanup := setupApiStore(t)
		defer cleanup()

		ts := time.Date(2026, 1, 1, 0, 5, 30, 0, time.UTC)
		mock.ExpectQuery(fetchWalletStampQuery).
			WithArgs(customerID, timeArg{expected: ts}, 1).
			WillReturnRows(sqlmock.NewRows([]string{"wallet_code"}).AddRow(nil))

		result := store.FetchWalletStamp(customerID, ts)

		require.True(t, result.Success())
		assert.Nil(t, result.Value())
	})

	t.Run("should return a retryable error when the query fails", func(t *testing.T) {
		store, mock, cleanup := setupApiStore(t)
		defer cleanup()

		ts := time.Date(2026, 1, 1, 0, 5, 30, 0, time.UTC)
		dbError := errors.New("database connection failed")
		mock.ExpectQuery(fetchWalletStampQuery).
			WithArgs(customerID, timeArg{expected: ts}, 1).
			WillReturnError(dbError)

		result := store.FetchWalletStamp(customerID, ts)

		assert.False(t, result.Success())
		assert.Equal(t, dbError, result.Error())
		assert.True(t, result.IsRetryable())
		assert.True(t, result.IsCapturable())
	})
}
