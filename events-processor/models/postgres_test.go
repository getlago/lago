package models

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getlago/lago/events-processor/config/database"
)

// setupPostgresStore runs the real queries on temporary tables, which hide the real ones. They exist only on the
// connection that created them, hence the single connection.
func setupPostgresStore(t *testing.T, tables ...string) (*ApiStore, func(sql string, args ...any)) {
	db, err := database.NewConnection(database.DBConfig{Url: os.Getenv("DATABASE_URL"), MaxConns: 1})
	require.NoError(t, err)
	t.Cleanup(db.Close)

	exec := func(sql string, args ...any) {
		require.NoError(t, db.Connection.Exec(sql, args...).Error)
	}
	for _, table := range tables {
		exec("CREATE TEMP TABLE " + table)
	}

	return NewApiStore(db), exec
}

func testUUID(i int) string {
	return fmt.Sprintf("00000000-0000-0000-0000-%012d", i)
}

func TestFetchTopWalletCodeOnPostgres(t *testing.T) {
	store, exec := setupPostgresStore(t,
		"customers (id uuid, top_wallet_code varchar)",
		"wallets (customer_id uuid, code varchar, status integer, expiration_at timestamp)",
	)

	type wallet struct {
		code         string
		status       int
		expirationAt any
	}
	code := "wallet_a"
	past, future := time.Now().UTC().Add(-time.Minute), time.Now().UTC().Add(time.Minute)

	// Every customer but one has the same code, so a wallet of another customer would be found without the join.
	cases := []struct {
		name     string
		topCode  any
		wallets  []wallet
		expected *string
	}{
		{"active without expiration", code, []wallet{{code, 0, nil}}, &code},
		{"expires later", code, []wallet{{code, 0, future}}, &code},
		{"expired", code, []wallet{{code, 0, past}}, nil},
		{"terminated", code, []wallet{{code, 1, nil}}, nil},
		{"terminated, with an active one of the same code", code, []wallet{{code, 1, nil}, {code, 0, nil}}, &code},
		{"only another customer has the wallet", code, nil, nil},
		{"renamed", code, []wallet{{"wallet_renamed", 0, nil}}, nil},
		{"no top wallet code", nil, []wallet{{code, 0, nil}}, nil},
	}

	for i, tc := range cases {
		exec("INSERT INTO customers VALUES (?, ?)", testUUID(i), tc.topCode)
		for _, w := range tc.wallets {
			exec("INSERT INTO wallets VALUES (?, ?, ?, ?)", testUUID(i), w.code, w.status, w.expirationAt)
		}
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := store.FetchTopWalletCode(testUUID(i))

			require.True(t, result.Success())
			assert.Equal(t, tc.expected, result.Value())
		})
	}
}

func TestFetchBillableMetricFlagOnPostgres(t *testing.T) {
	store, exec := setupPostgresStore(t,
		"organizations (id uuid, feature_flags varchar[])",
		"usage_attribution_types (organization_id uuid, deleted_at timestamp)",
		"billable_metrics (id uuid, organization_id uuid, code varchar, deleted_at timestamp)",
	)

	cases := []struct {
		flags    string
		expected bool
	}{
		{"{}", false},
		{"{other_flag}", false},
		{"{other_flag,top_prio_wallet_stamping}", true},
	}

	for i, tc := range cases {
		t.Run(tc.flags, func(t *testing.T) {
			exec("INSERT INTO organizations VALUES (?, ?::varchar[])", testUUID(i), tc.flags)
			exec("INSERT INTO billable_metrics VALUES (?, ?, 'api_calls', NULL)", testUUID(i), testUUID(i))

			result := store.FetchBillableMetric(testUUID(i), "api_calls")

			require.True(t, result.Success())
			assert.Equal(t, tc.expected, result.Value().HasTopPrioWalletStamping)
		})
	}
}
