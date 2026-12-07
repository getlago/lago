package pipeline

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestProgressRun(t *testing.T) {
	t.Run("marks the step done when it succeeds", func(t *testing.T) {
		progress := &Progress{}
		calls := 0

		assert.NoError(t, progress.Run(StepEnriched, func() error { calls++; return nil }))
		assert.NoError(t, progress.Run(StepEnriched, func() error { calls++; return nil }))

		assert.Equal(t, 1, calls)
		assert.True(t, progress.Done(StepEnriched))
		assert.False(t, progress.Done(StepFlagged))
	})

	t.Run("runs a failed step again", func(t *testing.T) {
		progress := &Progress{}
		failure := errors.New("unavailable")

		assert.ErrorIs(t, progress.Run(StepFlagged, func() error { return failure }), failure)
		assert.False(t, progress.Done(StepFlagged))

		calls := 0
		assert.NoError(t, progress.Run(StepFlagged, func() error { calls++; return nil }))
		assert.Equal(t, 1, calls)
	})
}
