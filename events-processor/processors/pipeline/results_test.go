package pipeline

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/getlago/lago/events-processor/tests"
)

func TestProduceFailedResult(t *testing.T) {
	producer := NewProducer[struct{}](&tests.MockMessageProducer{})

	t.Run("does not capture a failed push", func(t *testing.T) {
		err := producer.Produce(context.Background(), struct{}{}, "key", &tests.MockMessageProducer{Fail: true})

		result := ProduceFailedResult[bool](err, "produce_enriched_event", "Error producing enriched event")

		assert.False(t, result.IsRetryable())
		assert.False(t, result.IsCapturable())
		assert.Equal(t, "produce_enriched_event", result.ErrorCode())
	})

	t.Run("captures a marshal error", func(t *testing.T) {
		target := &tests.MockMessageProducer{}
		err := producer.Produce(context.Background(), make(chan int), "key", target)

		result := ProduceFailedResult[bool](err, "produce_enriched_event", "Error producing enriched event")

		assert.Equal(t, 0, target.ExecutionCount)
		assert.False(t, result.IsRetryable())
		assert.True(t, result.IsCapturable())
	})
}
