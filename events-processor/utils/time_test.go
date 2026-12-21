package utils

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

type expectedTime struct {
	timestamp   any
	parsedValue time.Time
}

func TestToTime(t *testing.T) {
	t.Run("With supported time format", func(t *testing.T) {
		valueInt, _ := time.Parse(time.RFC3339, "2025-03-03T13:03:29Z")
		valueFloat, _ := time.Parse(time.RFC3339, "2025-03-03T13:03:29.344Z")

		expectations := []expectedTime{
			{
				timestamp:   1741007009,
				parsedValue: valueInt,
			},
			{
				timestamp:   int64(1741007009),
				parsedValue: valueInt,
			},
			{
				timestamp:   float64(1741007009.344),
				parsedValue: valueFloat,
			},
			{
				timestamp:   fmt.Sprintf("%f", 1741007009.344),
				parsedValue: valueFloat,
			},
			{
				timestamp:   "1741007009",
				parsedValue: valueInt,
			},
			{
				timestamp:   "0",
				parsedValue: time.Unix(0, 0).UTC(),
			},
			{
				timestamp:   "2025-03-03T13:03:29Z",
				parsedValue: valueInt,
			},
			{
				timestamp:   "2025-03-03T13:03:29.344Z",
				parsedValue: valueFloat,
			},
			{
				timestamp:   "2025-03-03T15:03:29+02:00",
				parsedValue: valueInt,
			},
			{
				timestamp:   "2025-03-03T08:03:29.344-05:00",
				parsedValue: valueFloat,
			},
			{
				timestamp:   float64(1700000000.123),
				parsedValue: time.UnixMilli(1700000000123).UTC(),
			},
			{
				timestamp:   "1700000000.123",
				parsedValue: time.UnixMilli(1700000000123).UTC(),
			},
			{
				timestamp:   float64(1073741824.001),
				parsedValue: time.UnixMilli(1073741824001).UTC(),
			},
			{
				timestamp:   "1073741824.001",
				parsedValue: time.UnixMilli(1073741824001).UTC(),
			},
			{
				timestamp:   float64(16.002),
				parsedValue: time.UnixMilli(16002).UTC(),
			},
			{
				timestamp:   float64(1700000000.1239),
				parsedValue: time.UnixMilli(1700000000123).UTC(),
			},
		}

		for _, test := range expectations {
			result := ToTime(test.timestamp)
			assert.True(t, result.Success())
			assert.Equal(t, test.parsedValue, result.Value())
			assert.Equal(t, time.UTC, result.Value().Location())
		}
	})

	t.Run("With unsuported time format", func(t *testing.T) {
		for _, raw := range []string{
			"2025-03-03 13:03:29",
			"1741007009344000000",
			"-1",
			"1e400",
			"NaN",
			"Inf",
		} {
			result := ToTime(raw)
			assert.False(t, result.Success(), "expected failure for %q", raw)
			assert.Contains(t, result.ErrorMsg(), "unsupported timestamp")
			assert.Contains(t, result.ErrorMsg(), "not a Unix timestamp")
			assert.Contains(t, result.ErrorMsg(), "or RFC3339")
		}

		for _, raw := range []any{
			-1,
			int64(1741007009344000000),
			float64(-1),
			math.NaN(),
			math.Inf(1),
		} {
			result := ToTime(raw)
			assert.False(t, result.Success(), "expected failure for %v", raw)
		}
	})
}

type expectedTime64 struct {
	timestamp   any
	parsedValue float64
}

func TestToFloat64Timestamp(t *testing.T) {
	t.Run("With supported time format", func(t *testing.T) {
		expectations := []expectedTime64{
			{
				timestamp:   1741007009,
				parsedValue: 1741007009.0,
			},
			{
				timestamp:   int64(1741007009),
				parsedValue: 1741007009.0,
			},
			{
				timestamp:   float64(1741007009.344),
				parsedValue: 1741007009.344,
			},
			{
				timestamp:   fmt.Sprintf("%f", 1741007009.344),
				parsedValue: 1741007009.344,
			},
			{
				timestamp:   "1741007009",
				parsedValue: 1741007009.0,
			},
			{
				timestamp:   "0",
				parsedValue: 0.0,
			},
			{
				timestamp:   "1741007009.000001",
				parsedValue: 1741007009.000,
			},
			{
				timestamp:   "2025-03-03T13:03:29Z",
				parsedValue: 1741007009.0,
			},
			{
				timestamp:   "2025-03-03T13:03:29.344Z",
				parsedValue: 1741007009.344,
			},
			{
				timestamp:   float64(1700000000.123),
				parsedValue: 1700000000.123,
			},
			{
				timestamp:   "1700000000.123",
				parsedValue: 1700000000.123,
			},
			{
				timestamp:   float64(1073741824.001),
				parsedValue: 1073741824.001,
			},
			{
				timestamp:   "1073741824.001",
				parsedValue: 1073741824.001,
			},
			{
				timestamp:   float64(1700000000.1239),
				parsedValue: 1700000000.123,
			},
		}

		for _, test := range expectations {
			result := ToFloat64Timestamp(test.timestamp)
			assert.True(t, result.Success())
			assert.Equal(t, test.parsedValue, result.Value())
		}
	})

	t.Run("With unsuported time format", func(t *testing.T) {
		for _, raw := range []string{
			"2025-03-03 13:03:29",
			"1741007009344000000",
			"-1",
			"1e400",
			"NaN",
			"Inf",
		} {
			result := ToFloat64Timestamp(raw)
			assert.False(t, result.Success(), "expected failure for %q", raw)
			assert.Contains(t, result.ErrorMsg(), "unsupported timestamp")
			assert.Contains(t, result.ErrorMsg(), "not a Unix timestamp")
			assert.Contains(t, result.ErrorMsg(), "or RFC3339")
		}
	})
}

func TestCustomTime(t *testing.T) {
	t.Run("With expected time format", func(t *testing.T) {
		ct := &CustomTime{}

		time := "2025-03-03T13:03:29"
		err := ct.UnmarshalJSON([]byte(time))
		assert.NoError(t, err)
		assert.Equal(t, time, ct.String())

		json, err := ct.MarshalJSON()
		assert.NoError(t, err)

		data := make([]byte, 0, 21)
		assert.Equal(t, json, fmt.Appendf(data, "\"%s\"", time))
	})

	t.Run("With invalid time format", func(t *testing.T) {
		ct := &CustomTime{}

		err := ct.UnmarshalJSON([]byte(`"2025-03-03 13:03:29"`))
		assert.Error(t, err)

		err = ct.UnmarshalJSON([]byte(`"1741007009344000000"`))
		assert.Error(t, err)
	})

	t.Run("When timestamp is a unix timestamp sent as string", func(t *testing.T) {
		ct := &CustomTime{}
		time := "1744335427"
		expectedTime := "2025-04-11T01:37:07"

		err := ct.UnmarshalJSON([]byte(time))
		assert.NoError(t, err)
		assert.Equal(t, expectedTime, ct.String())

		json, err := ct.MarshalJSON()
		assert.NoError(t, err)

		data := make([]byte, 0, 21)
		assert.Equal(t, json, fmt.Appendf(data, "\"%s\"", expectedTime))
	})
}
