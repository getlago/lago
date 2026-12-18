package utils

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	minUnixTimestampSeconds int64 = 0
	maxUnixTimestampSeconds int64 = 253402300799 // 9999-12-31T23:59:59Z
)

type parsedTimestamp struct {
	isTime      bool
	timeValue   time.Time
	seconds     int64
	nanoseconds int64
	floatValue  float64
}

func validateUnixSeconds(seconds int64) error {
	if seconds < minUnixTimestampSeconds || seconds > maxUnixTimestampSeconds {
		return fmt.Errorf("unix timestamp %d out of supported range [%d, %d]", seconds, minUnixTimestampSeconds, maxUnixTimestampSeconds)
	}
	return nil
}

func parseUnixFloat(floatTimestamp float64) (parsedTimestamp, error) {
	if math.IsNaN(floatTimestamp) || math.IsInf(floatTimestamp, 0) {
		return parsedTimestamp{}, fmt.Errorf("unix timestamp %v is not finite", floatTimestamp)
	}
	if floatTimestamp < float64(minUnixTimestampSeconds) || floatTimestamp > float64(maxUnixTimestampSeconds) {
		return parsedTimestamp{}, fmt.Errorf("unix timestamp %g out of supported range [%d, %d]", floatTimestamp, minUnixTimestampSeconds, maxUnixTimestampSeconds)
	}

	millis := unixFloatMillis(floatTimestamp)
	seconds := millis / 1000
	nanoseconds := (millis % 1000) * int64(time.Millisecond)
	return parsedTimestamp{
		seconds:     seconds,
		nanoseconds: nanoseconds,
		floatValue:  float64(millis) / 1000,
	}, nil
}

// Reads the milliseconds off the shortest decimal form: math.Trunc(f*1000) rounds 1 ms
// low just above a power of two (1073741824.001 gives .000).
func unixFloatMillis(floatTimestamp float64) int64 {
	intPart, fracPart, _ := strings.Cut(strconv.FormatFloat(floatTimestamp, 'f', -1, 64), ".")
	seconds, _ := strconv.ParseInt(intPart, 10, 64)
	millis, _ := strconv.ParseInt((fracPart + "000")[:3], 10, 64)
	return seconds*1000 + millis
}

func parseTimestampString(timestamp string) (parsedTimestamp, error) {
	var unixErr error

	if intTimestamp, intErr := strconv.ParseInt(timestamp, 10, 64); intErr == nil {
		if err := validateUnixSeconds(intTimestamp); err == nil {
			return parsedTimestamp{
				seconds:    intTimestamp,
				floatValue: float64(intTimestamp),
			}, nil
		} else {
			unixErr = err
		}
	} else {
		floatTimestamp, floatErr := strconv.ParseFloat(timestamp, 64)
		if floatErr == nil {
			parsed, rangeErr := parseUnixFloat(floatTimestamp)
			if rangeErr == nil {
				return parsed, nil
			}
			unixErr = rangeErr
		} else {
			unixErr = floatErr
		}
	}

	timeValue, timeError := time.Parse(time.RFC3339, timestamp)
	if timeError == nil {
		return parsedTimestamp{
			isTime:     true,
			timeValue:  timeValue.UTC(),
			floatValue: float64(timeValue.UnixMilli()) / 1e3,
		}, nil
	}

	return parsedTimestamp{}, fmt.Errorf("unsupported timestamp %q: not a Unix timestamp (%v) or RFC3339 (%v)", timestamp, unixErr, timeError)
}

func ToTime(timestamp any) Result[time.Time] {
	switch timestamp := timestamp.(type) {
	case string:
		parsed, err := parseTimestampString(timestamp)
		if err != nil {
			return FailedResult[time.Time](err)
		}
		if parsed.isTime {
			return SuccessResult(parsed.timeValue)
		}
		return SuccessResult(time.Unix(parsed.seconds, parsed.nanoseconds).In(time.UTC).Truncate(time.Millisecond))

	case int:
		seconds := int64(timestamp)
		if err := validateUnixSeconds(seconds); err != nil {
			return FailedResult[time.Time](err)
		}
		return SuccessResult(time.Unix(seconds, 0).In(time.UTC).Truncate(time.Millisecond))

	case int64:
		if err := validateUnixSeconds(timestamp); err != nil {
			return FailedResult[time.Time](err)
		}
		return SuccessResult(time.Unix(timestamp, 0).In(time.UTC).Truncate(time.Millisecond))

	case float64:
		parsed, err := parseUnixFloat(timestamp)
		if err != nil {
			return FailedResult[time.Time](err)
		}
		return SuccessResult(time.Unix(parsed.seconds, parsed.nanoseconds).In(time.UTC).Truncate(time.Millisecond))

	default:
		return FailedResult[time.Time](fmt.Errorf("Unsupported timestamp type: %T", timestamp))
	}
}

func ToFloat64Timestamp(timeValue any) Result[float64] {
	switch timestamp := timeValue.(type) {
	case string:
		parsed, err := parseTimestampString(timestamp)
		if err != nil {
			return FailedResult[float64](err)
		}
		return SuccessResult(parsed.floatValue)

	case int:
		seconds := int64(timestamp)
		if err := validateUnixSeconds(seconds); err != nil {
			return FailedResult[float64](err)
		}
		return SuccessResult(float64(seconds))

	case int64:
		if err := validateUnixSeconds(timestamp); err != nil {
			return FailedResult[float64](err)
		}
		return SuccessResult(float64(timestamp))

	case float64:
		parsed, err := parseUnixFloat(timestamp)
		if err != nil {
			return FailedResult[float64](err)
		}
		return SuccessResult(parsed.floatValue)

	default:
		return FailedResult[float64](fmt.Errorf("Unsupported timestamp type: %T", timestamp))
	}
}

type CustomTime time.Time

func (ct *CustomTime) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), "\"")
	if s == "null" || s == "" {
		return nil
	}

	t, err := time.Parse("2006-01-02T15:04:05", s)
	if err != nil {
		// value could be a Unix timestamp encoded as a string
		timeResult := ToTime(s)
		if timeResult.Failure() {
			return err
		}

		t = timeResult.value
	}

	*ct = CustomTime(t)
	return nil
}

func (ct CustomTime) MarshalJSON() ([]byte, error) {
	t := time.Time(ct)
	if t.IsZero() {
		return []byte("null"), nil
	}

	data := make([]byte, 0, 21) // 19 characters for time format and 2 for quotes
	return fmt.Appendf(data, "\"%s\"", t.Format("2006-01-02T15:04:05")), nil
}

func (ct CustomTime) Time() time.Time {
	return time.Time(ct)
}

func (ct CustomTime) String() string {
	return ct.Time().Format("2006-01-02T15:04:05")
}

type NullTime struct {
	sql.NullTime
}

func (nt *NullTime) Scan(value interface{}) error {
	return nt.NullTime.Scan(value)
}

func (nt NullTime) Value() (driver.Value, error) {
	return nt.NullTime.Value()
}

func (nt *NullTime) MarshalJSON() ([]byte, error) {
	if !nt.Valid {
		return []byte("null"), nil
	}
	return json.Marshal(nt.Time.UnixMicro())
}

func (nt *NullTime) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		nt.Valid = false
		return nil
	}

	// Try to parse as int64 (microseconds)
	var microseconds int64
	if err := json.Unmarshal(data, &microseconds); err == nil {
		nt.Time = time.UnixMicro(microseconds).UTC()
		nt.Valid = true
		return nil
	}

	// Try to parse timestamp as string
	var timestampStr string
	if err := json.Unmarshal(data, &timestampStr); err != nil {
		return err
	}

	if timestampStr == "" {
		nt.Valid = false
		return nil
	}

	if t, err := time.Parse(time.RFC3339, timestampStr); err == nil {
		nt.Time = t
		nt.Valid = true
		return nil
	}

	return fmt.Errorf("unable to parse timestamp string: %s", timestampStr)
}

func NewNullTime(t time.Time) NullTime {
	return NullTime{
		NullTime: sql.NullTime{
			Time:  t,
			Valid: true,
		},
	}
}

func NowNullTime() NullTime {
	return NewNullTime(time.Now())
}
