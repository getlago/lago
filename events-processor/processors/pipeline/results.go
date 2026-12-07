package pipeline

import (
	"errors"

	"github.com/getlago/lago/events-processor/utils"
)

// FailedResult wraps a failure with the error details the dead letter queue
// reports, keeping whether it is retryable and capturable.
func FailedResult[T any](r utils.AnyResult, code string, message string) utils.Result[T] {
	result := utils.FailedResult[T](r.Error()).AddErrorDetails(code, message)
	result.Retryable = r.IsRetryable()
	result.Capture = r.IsCapturable()
	return result
}

// ProduceFailedResult reports a message that could not be produced. It is not retried:
// the Kafka client already retries a push until it succeeds or fails for good. A failed push
// is not captured, as the Kafka producer already reports it to Sentry; a marshal error is.
func ProduceFailedResult[T any](err error, code string, message string) utils.Result[T] {
	result := utils.FailedResult[T](err).NonRetryable().AddErrorDetails(code, message)

	var pushErr pushError
	if errors.As(err, &pushErr) {
		return result.NonCapturable()
	}

	return result
}
