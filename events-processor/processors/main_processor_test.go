package processors

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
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
