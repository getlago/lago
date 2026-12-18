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
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL is not set")
	}

	db, err := database.NewConnection(database.DBConfig{Url: url, MaxConns: 1})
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
		`wallets (id uuid, customer_id uuid, code varchar, status integer, expiration_at timestamp, created_at timestamp,
			priority integer, balance_cents bigint, ongoing_balance_cents bigint, allowed_fee_types varchar[],
			balance_currency varchar)`,
		"wallet_targets (wallet_id uuid, billable_metric_id uuid)",
		"plans (id uuid, amount_currency varchar)",
	)

	type wallet struct {
		code      any
		priority  int
		status    int
		expires   time.Duration
		created   time.Duration
		empty     bool
		overdrawn bool
		spent     bool
		feeTypes  string
		metrics   []string
		currency  string
	}
	const a, b = "wallet_a", "wallet_b"
	metric, otherMetric := testUUID(901), testUUID(902)
	planID := testUUID(903)
	exec("INSERT INTO plans VALUES (?, 'EUR'), (?, 'USD')", planID, testUUID(904))
	now := time.Now().UTC()

	cases := []struct {
		name     string
		wallets  []wallet
		expected string
	}{
		{"no wallet", nil, ""},
		{"lowest priority number first", []wallet{{code: b, priority: 20}, {code: a, priority: 10}}, a},
		{"same priority: the one that expires", []wallet{{code: b}, {code: a, expires: time.Hour}}, a},
		{"same priority: the one that expires first", []wallet{{code: b, expires: 2 * time.Hour}, {code: a, expires: time.Hour}}, a},
		{"same priority and expiration: the oldest", []wallet{{code: b, created: -time.Hour}, {code: a, created: -2 * time.Hour}}, a},
		{"priority before the expiration date", []wallet{{code: b, priority: 20, expires: time.Hour}, {code: a, priority: 10}}, a},
		{"expiration date before the creation date", []wallet{{code: b, created: -2 * time.Hour}, {code: a, expires: time.Hour, created: -time.Hour}}, a},
		{"first one overdrawn", []wallet{{code: a, priority: 10, overdrawn: true}, {code: b, priority: 20}}, b},
		{"first one used up", []wallet{{code: a, priority: 10, empty: true}, {code: b, priority: 20}}, b},
		{"first one spent but its ongoing balance not refreshed", []wallet{{code: a, priority: 10, spent: true}, {code: b, priority: 20}}, b},
		{"first one expired but still active", []wallet{{code: a, priority: 10, expires: -time.Minute}, {code: b, priority: 20}}, b},
		{"first one terminated", []wallet{{code: a, priority: 10, status: 1}, {code: b, priority: 20}}, b},
		{"first one without a code", []wallet{{code: nil, priority: 10}, {code: "", priority: 11}, {code: b, priority: 20}}, b},
		{"all used up", []wallet{{code: a, empty: true}, {code: b, empty: true}}, ""},
		{"first one limited to the metric", []wallet{{code: a, priority: 10, metrics: []string{otherMetric, metric}}, {code: b, priority: 20}}, a},
		{"first one limited to another metric", []wallet{{code: a, priority: 10, metrics: []string{otherMetric}}, {code: b, priority: 20}}, b},
		{"first one limited to charges", []wallet{{code: a, priority: 10, feeTypes: "subscription,charge"}, {code: b, priority: 20}}, a},
		{"first one limited to subscription fees", []wallet{{code: a, priority: 10, feeTypes: "subscription"}, {code: b, priority: 20}}, b},
		{"subscription fees and the metric", []wallet{{code: a, priority: 10, feeTypes: "subscription", metrics: []string{metric}}, {code: b, priority: 20}}, a},
		{"charges and another metric", []wallet{{code: a, priority: 10, feeTypes: "charge", metrics: []string{otherMetric}}, {code: b, priority: 20}}, a},
		{"first one in another currency than the plan", []wallet{{code: a, priority: 10, currency: "USD"}, {code: b, priority: 20}}, b},
		{"the only one is in another currency than the plan", []wallet{{code: a, currency: "USD"}}, ""},
		{"the only one is limited to another metric", []wallet{{code: a, metrics: []string{otherMetric}}}, ""},
	}

	// All the customers are inserted first, so a query that ignores the customer finds another one's wallet.
	walletID := 1000
	for i, tc := range cases {
		for _, w := range tc.wallets {
			walletID++
			var expirationAt any
			if w.expires != 0 {
				expirationAt = now.Add(w.expires)
			}
			balance, ongoingBalance := 1, 1
			if w.spent {
				balance = 0
			}
			if w.empty {
				ongoingBalance = 0
			}
			if w.overdrawn {
				ongoingBalance = -500
			}
			currency := "EUR"
			if w.currency != "" {
				currency = w.currency
			}
			exec("INSERT INTO wallets VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, string_to_array(?, ',')::varchar[], ?)",
				testUUID(walletID), testUUID(i), w.code, w.status, expirationAt, now.Add(w.created), w.priority, balance, ongoingBalance, w.feeTypes, currency)
			for _, metricID := range w.metrics {
				exec("INSERT INTO wallet_targets VALUES (?, ?)", testUUID(walletID), metricID)
			}
		}
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := store.FetchTopWalletCode(&Subscription{CustomerID: testUUID(i), PlanID: planID}, metric)

			require.True(t, result.Success())
			if tc.expected == "" {
				assert.Nil(t, result.Value())
				return
			}
			require.NotNil(t, result.Value())
			assert.Equal(t, tc.expected, *result.Value())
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
