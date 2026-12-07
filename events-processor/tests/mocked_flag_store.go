package tests

import (
	"context"
	"sync"
)

type MockFlagStore struct {
	Key            string
	ExecutionCount int
	ReturnedError  error

	// Guards the fields above for flags set from a goroutine.
	mu sync.Mutex
}

func (mfs *MockFlagStore) Flag(_ context.Context, key string) error {
	mfs.mu.Lock()
	defer mfs.mu.Unlock()

	mfs.ExecutionCount++
	mfs.Key = key

	return mfs.ReturnedError
}

// Executions returns ExecutionCount, safe to read while a goroutine flags.
func (mfs *MockFlagStore) Executions() int {
	mfs.mu.Lock()
	defer mfs.mu.Unlock()

	return mfs.ExecutionCount
}
