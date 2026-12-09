package kafka

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
)

type fakeClient struct {
	mu        sync.Mutex
	committed []int64
	paused    bool
	pauses    int
}

func (c *fakeClient) CommitRecords(_ context.Context, rs ...*kgo.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, r := range rs {
		c.committed = append(c.committed, r.Offset)
	}
	return nil
}

func (c *fakeClient) PauseFetchPartitions(_ map[string][]int32) map[string][]int32 {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.paused = true
	c.pauses++
	return nil
}

func (c *fakeClient) ResumeFetchPartitions(_ map[string][]int32) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.paused = false
}

func (c *fakeClient) commits() []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]int64(nil), c.committed...)
}

func (c *fakeClient) isPaused() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.paused
}

// fakeBatch reports pendingRounds[i] records left to retry after the i-th round, then none.
// The pending records are the last ones of the batch. release, when set, holds each round.
type fakeBatch struct {
	mu            sync.Mutex
	records       []*kgo.Record
	pendingRounds []int
	rounds        int
	release       chan struct{}
}

func (b *fakeBatch) Process(_ context.Context) PendingRecords {
	if b.release != nil {
		<-b.release
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	round := b.rounds
	b.rounds++
	if round >= len(b.pendingRounds) || b.pendingRounds[round] == 0 {
		return PendingRecords{}
	}

	return PendingRecords{
		Count:       b.pendingRounds[round],
		FirstOffset: b.records[len(b.records)-b.pendingRounds[round]].Offset,
		LastOffset:  b.records[len(b.records)-1].Offset,
		ErrorCodes:  []string{"fetch_subscription"},
		Err:         errors.New("connection refused"),
	}
}

func (b *fakeBatch) processed() int {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.rounds
}

func records(offsets ...int64) []*kgo.Record {
	result := make([]*kgo.Record, 0, len(offsets))
	for _, offset := range offsets {
		result = append(result, &kgo.Record{Topic: "events_raw", Offset: offset})
	}
	return result
}

type consumerTestEnv struct {
	client   *fakeClient
	consumer *PartitionConsumer

	mu      sync.Mutex
	batches map[int64]*fakeBatch
}

func (env *consumerTestEnv) batch(offset int64) *fakeBatch {
	env.mu.Lock()
	defer env.mu.Unlock()

	return env.batches[offset]
}

// setupConsumer runs a partition consumer whose batch starting at an offset of pendingRounds
// keeps records pending for those rounds.
func setupConsumer(t *testing.T, pendingRounds map[int64][]int, backoff time.Duration) *consumerTestEnv {
	return setupBlockingConsumer(t, pendingRounds, backoff, nil)
}

// setupBlockingConsumer holds every round until release receives.
func setupBlockingConsumer(t *testing.T, pendingRounds map[int64][]int, backoff time.Duration, release chan struct{}) *consumerTestEnv {
	env := &consumerTestEnv{client: &fakeClient{}, batches: make(map[int64]*fakeBatch)}

	newBatch := func(rs []*kgo.Record) RecordBatch {
		env.mu.Lock()
		defer env.mu.Unlock()

		batch := &fakeBatch{records: rs, pendingRounds: pendingRounds[rs[0].Offset], release: release}
		env.batches[rs[0].Offset] = batch
		return batch
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	env.consumer = newPartitionConsumer(env.client, logger, "events_raw", 0, newBatch)
	env.consumer.backoffMin = backoff
	env.consumer.backoffMax = backoff

	go env.consumer.consume(context.Background())
	t.Cleanup(func() {
		env.consumer.closeQuitChannel()
		<-env.consumer.done
	})

	return env
}

func TestPartitionConsumer(t *testing.T) {
	t.Run("commits the last record of a processed batch", func(t *testing.T) {
		env := setupConsumer(t, nil, time.Millisecond)

		env.consumer.enqueue(records(1, 2, 3))

		assert.Eventually(t, func() bool { return len(env.client.commits()) == 1 }, time.Second, time.Millisecond)
		assert.Equal(t, []int64{3}, env.client.commits())
	})

	t.Run("retries a batch until no record is pending, then commits it", func(t *testing.T) {
		env := setupConsumer(t, map[int64][]int{1: {2, 1}}, time.Millisecond)

		env.consumer.enqueue(records(1, 2, 3))

		// The records before the first pending one are committed while the others are retried.
		assert.Eventually(t, func() bool { return len(env.client.commits()) == 3 }, time.Second, time.Millisecond)
		assert.Equal(t, []int64{1, 2, 3}, env.client.commits())
		assert.Equal(t, 3, env.batch(1).processed())
		assert.Eventually(t, func() bool { return !env.client.isPaused() }, time.Second, time.Millisecond)
	})

	t.Run("does not commit a later batch before the retried one is processed", func(t *testing.T) {
		release := make(chan struct{})
		env := setupBlockingConsumer(t, map[int64][]int{1: {1, 1, 1}}, time.Millisecond, release)
		t.Cleanup(func() { close(release) })

		env.consumer.enqueue(records(1, 2))
		release <- struct{}{}
		require.Eventually(t, func() bool { return env.client.isPaused() }, time.Second, time.Millisecond)
		env.consumer.enqueue(records(3, 4))

		// The third round has started, so the first two have returned their pending record.
		release <- struct{}{}
		release <- struct{}{}
		assert.Equal(t, []int64{1}, env.client.commits())

		// The fourth round succeeds, then the next batch is processed.
		release <- struct{}{}
		release <- struct{}{}
		assert.Eventually(t, func() bool { return len(env.client.commits()) == 3 }, time.Second, time.Millisecond)
		assert.Equal(t, []int64{1, 2, 4}, env.client.commits())
	})

	t.Run("stops without committing when the partition is revoked while retrying", func(t *testing.T) {
		env := setupConsumer(t, map[int64][]int{1: {1, 1, 1}}, time.Hour)

		env.consumer.enqueue(records(1, 2))
		require.Eventually(t, func() bool { return env.client.isPaused() }, time.Second, time.Millisecond)

		env.consumer.closeQuitChannel()

		select {
		case <-env.consumer.done:
		case <-time.After(time.Second):
			t.Fatal("the consumer did not stop during its backoff")
		}
		// Only the record before the pending one is committed.
		assert.Equal(t, []int64{1}, env.client.commits())
		// The partition is resumed on exit, since a paused partition would stay paused once assigned again.
		assert.False(t, env.client.isPaused())
	})

	t.Run("pauses the partition while batches pile up", func(t *testing.T) {
		release := make(chan struct{})
		env := setupBlockingConsumer(t, nil, time.Millisecond, release)
		t.Cleanup(func() { close(release) })

		env.consumer.enqueue(records(1))
		require.Eventually(t, func() bool { return env.batch(1) != nil }, time.Second, time.Millisecond)

		env.consumer.enqueue(records(2))
		assert.False(t, env.client.isPaused())

		env.consumer.enqueue(records(3))
		assert.True(t, env.client.isPaused())

		// The partition stays paused while a batch is waiting, and resumes once none is.
		release <- struct{}{}
		require.Eventually(t, func() bool { return env.batch(2) != nil }, time.Second, time.Millisecond)
		assert.True(t, env.client.isPaused())

		release <- struct{}{}
		require.Eventually(t, func() bool { return env.batch(3) != nil }, time.Second, time.Millisecond)
		assert.False(t, env.client.isPaused())
		assert.Equal(t, 1, env.client.pauses)
	})

	t.Run("does not block the poll loop while a batch is retried", func(t *testing.T) {
		env := setupConsumer(t, map[int64][]int{1: {1, 1, 1, 1, 1}}, 50*time.Millisecond)

		env.consumer.enqueue(records(1))
		require.Eventually(t, func() bool { return env.batch(1) != nil }, time.Second, time.Millisecond)

		done := make(chan struct{})
		go func() {
			env.consumer.enqueue(records(2))
			env.consumer.enqueue(records(3))
			env.consumer.enqueue(records(4))
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("enqueue blocked while the partition was retried")
		}
		assert.True(t, env.client.isPaused())
	})
}

// fakePollClient returns the same fetches on every poll, so a test can inject
// the transient fetch errors a live broker only produces on a network blip.
type fakePollClient struct {
	mu         sync.Mutex
	fetches    kgo.Fetches
	polls      int
	rebalances int
	closed     bool
}

func (c *fakePollClient) PollRecords(_ context.Context, _ int) kgo.Fetches {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.polls++
	return c.fetches
}

func (c *fakePollClient) AllowRebalance() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.rebalances++
}

func (c *fakePollClient) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.closed = true
}

func (c *fakePollClient) pollCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.polls
}

// The issue's error: a transient fetch error while franz-go's own group
// management is already retrying.
var transientFetchError = errors.New(
	"unable to join group session: unable to dial: dial tcp: lookup redpanda: no such host",
)

func fetchesWithError(err error, records ...*kgo.Record) kgo.Fetches {
	return kgo.Fetches{
		{Topics: []kgo.FetchTopic{
			{
				Topic: "events_raw",
				Partitions: []kgo.FetchPartition{
					{Partition: 0, Err: err},
					{Partition: 1, Records: records},
				},
			},
		}},
	}
}

func setupConsumerGroup(client pollClient) *ConsumerGroup {
	return &ConsumerGroup{
		consumers: map[TopicPartition]*PartitionConsumer{},
		client:    client,
		logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		newBatch: func(records []*kgo.Record) RecordBatch {
			return &fakeBatch{records: records}
		},
	}
}

// pollRecords used to panic on any non-context fetch error, crashing the
// process without closing the client: no LeaveGroup was sent, and a restarted
// member stalled on the dead member's session timeout (#911).
func TestConsumerGroupPollRecords(t *testing.T) {
	t.Run("does not panic on a transient fetch error", func(t *testing.T) {
		client := &fakePollClient{fetches: fetchesWithError(transientFetchError, records(1, 2, 3)...)}
		cg := setupConsumerGroup(client)

		require.NotPanics(t, func() {
			assert.True(t, cg.pollRecords(context.Background()))
		})
	})

	t.Run("keeps polling after a transient fetch error", func(t *testing.T) {
		client := &fakePollClient{fetches: fetchesWithError(transientFetchError)}
		cg := setupConsumerGroup(client)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			for {
				if client.pollCount() >= 3 {
					cancel()
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()

		require.NotPanics(t, func() { cg.poll(ctx) })
		assert.GreaterOrEqual(t, client.pollCount(), 3)
	})

	t.Run("stops on a context error without panicking", func(t *testing.T) {
		client := &fakePollClient{fetches: fetchesWithError(context.Canceled)}
		cg := setupConsumerGroup(client)

		require.NotPanics(t, func() {
			assert.False(t, cg.pollRecords(context.Background()))
		})
	})
}
