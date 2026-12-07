package processors

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRetryMaxAge(t *testing.T) {
	tests := []struct {
		name     string
		value    string
		expected time.Duration
	}{
		{"defaults to 12 hours when unset", "", 12 * time.Hour},
		{"reads a duration", "30m", 30 * time.Minute},
		{"reads 0 as no retry", "0", 0},
		{"falls back to the default on an invalid value", "twelve hours", 12 * time.Hour},
		{"falls back to the default on a negative value", "-1h", 12 * time.Hour},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(envLagoEventsProcessorRetryMaxAge, test.value)

			assert.Equal(t, test.expected, retryMaxAge())
		})
	}
}

func TestInitContractFlagStore(t *testing.T) {
	setRedisStoreEnv := func(t *testing.T, url string) {
		t.Setenv(envLagoRedisStoreURL, url)
		t.Setenv(envLagoRedisStoreDB, "")
		t.Setenv(envLagoRedisStorePassword, "")
		t.Setenv(envLagoRedisStoreTLS, "false")
	}

	t.Run("returns no store without LAGO_REDIS_STORE_URL", func(t *testing.T) {
		setRedisStoreEnv(t, "")

		flagger, closeStore := initContractFlagStore(context.Background())
		defer closeStore()

		// A nil interface: a typed nil *FlagStore would be flagged into and panic.
		assert.True(t, flagger == nil)
	})

	t.Run("returns no store when the store database is not a number", func(t *testing.T) {
		setRedisStoreEnv(t, "localhost:6379")
		t.Setenv(envLagoRedisStoreDB, "one")

		flagger, closeStore := initContractFlagStore(context.Background())
		defer closeStore()

		assert.True(t, flagger == nil)
	})

	t.Run("flags into the contract refreshed set", func(t *testing.T) {
		redis := miniredis.RunT(t)
		setRedisStoreEnv(t, redis.Addr())

		flagger, closeStore := initContractFlagStore(context.Background())
		defer closeStore()

		require.NotNil(t, flagger)
		require.NoError(t, flagger.Flag(context.Background(), "org:ctr"))

		members, err := redis.ZMembers("contract_refreshed_v1")
		require.NoError(t, err)
		assert.Len(t, members, 1)
	})

	t.Run("keeps the store when Redis can't be reached at boot, and flags once it is back", func(t *testing.T) {
		redis := miniredis.RunT(t)
		setRedisStoreEnv(t, redis.Addr())
		redis.Close()

		flagger, closeStore := initContractFlagStore(context.Background())
		defer closeStore()

		require.NotNil(t, flagger)
		assert.Error(t, flagger.Flag(context.Background(), "org:ctr"))

		require.NoError(t, redis.Restart())
		require.NoError(t, flagger.Flag(context.Background(), "org:ctr"))

		members, err := redis.ZMembers("contract_refreshed_v1")
		require.NoError(t, err)
		assert.Len(t, members, 1)
	})
}
