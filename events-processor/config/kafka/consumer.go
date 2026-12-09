package kafka

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"golang.org/x/sync/errgroup"

	"github.com/getlago/lago/events-processor/config/tracing"
	"github.com/getlago/lago/events-processor/utils"
)

const (
	retryBackoffMin = time.Second
	retryBackoffMax = 30 * time.Second

	// Pausing drops the records the client already fetched for the partition, which it then
	// fetches again: a busy partition keeps one batch waiting before it is paused, and resumes
	// only once no batch is waiting, so that a partition catching up is not paused on every batch.
	maxWaitingBatches = 1
)

// RecordBatch processes the records of one poll. Process can be called again on the
// records it reported as pending.
type RecordBatch interface {
	Process(ctx context.Context) PendingRecords
}

// PendingRecords describes the records of a batch that must be processed again.
type PendingRecords struct {
	Count       int
	FirstOffset int64
	LastOffset  int64
	ErrorCodes  []string
	Err         error
}

type ConsumerGroupConfig struct {
	Topic         string
	ConsumerGroup string
	NewBatch      func([]*kgo.Record) RecordBatch
}

type TopicPartition struct {
	topic     string
	partition int32
}

// partitionClient is the part of the Kafka client a partition consumer uses.
type partitionClient interface {
	CommitRecords(ctx context.Context, rs ...*kgo.Record) error
	PauseFetchPartitions(topicPartitions map[string][]int32) map[string][]int32
	ResumeFetchPartitions(topicPartitions map[string][]int32)
}

// PartitionConsumer processes the batches of one partition in order. The poll loop hands
// batches over without waiting: the partition's fetches are paused instead, while batches pile
// up or while one is retried, so that other partitions and rebalances are never held up.
type PartitionConsumer struct {
	client    partitionClient
	logger    *slog.Logger
	topic     string
	partition int32

	quit     chan struct{}
	done     chan struct{}
	wake     chan struct{}
	newBatch func([]*kgo.Record) RecordBatch

	backoffMin time.Duration
	backoffMax time.Duration

	// Guards the fields below, shared with the poll loop.
	mu       sync.Mutex
	queue    [][]*kgo.Record
	retrying bool
	paused   bool

	// Ensure quit channel is only closed once
	atomicQuitClosing sync.Once
}

// pollClient is the part of the Kafka client the poll loop uses. The real
// client is a *kgo.Client; tests substitute a fake so they can inject fetch
// errors that a live broker only produces on a transient failure.
type pollClient interface {
	PollRecords(ctx context.Context, maxRecords int) kgo.Fetches
	AllowRebalance()
	Close()
}

type ConsumerGroup struct {
	consumers map[TopicPartition]*PartitionConsumer
	client    pollClient
	newBatch  func([]*kgo.Record) RecordBatch
	logger    *slog.Logger
}

func newPartitionConsumer(client partitionClient, logger *slog.Logger, topic string, partition int32, newBatch func([]*kgo.Record) RecordBatch) *PartitionConsumer {
	return &PartitionConsumer{
		client:     client,
		logger:     logger,
		topic:      topic,
		partition:  partition,
		quit:       make(chan struct{}),
		done:       make(chan struct{}),
		wake:       make(chan struct{}, 1),
		newBatch:   newBatch,
		backoffMin: retryBackoffMin,
		backoffMax: retryBackoffMax,
	}
}

func (pc *PartitionConsumer) consume(ctx context.Context) {
	defer close(pc.done)
	// Paused partitions stay paused in the client, even once revoked and assigned again.
	defer pc.client.ResumeFetchPartitions(pc.topicPartitions())

	pc.logger.Info(fmt.Sprintf("Starting consume for topic %s partition %d\n", pc.topic, pc.partition))
	defer pc.logger.Info(fmt.Sprintf("Closing consume for topic %s partition %d\n", pc.topic, pc.partition))

	for {
		records, ok := pc.next(ctx)
		if !ok {
			return
		}

		if !pc.processRecordsAndCommit(ctx, records) {
			return
		}
	}
}

// enqueue is called by the poll loop and never blocks.
func (pc *PartitionConsumer) enqueue(records []*kgo.Record) {
	pc.mu.Lock()
	pc.queue = append(pc.queue, records)
	pc.updatePauseLocked()
	pc.mu.Unlock()

	select {
	case pc.wake <- struct{}{}:
	default:
	}
}

// next returns the next batch, or false once the consumer must stop.
func (pc *PartitionConsumer) next(ctx context.Context) ([]*kgo.Record, bool) {
	for {
		select {
		case <-pc.quit:
			pc.logger.Info("partition consumer quit")
			return nil, false
		case <-ctx.Done():
			pc.logger.Info("partition consumer context canceled")
			return nil, false
		default:
		}

		pc.mu.Lock()
		if len(pc.queue) > 0 {
			records := pc.queue[0]
			pc.queue = pc.queue[1:]
			pc.updatePauseLocked()
			pc.mu.Unlock()
			return records, true
		}
		pc.mu.Unlock()

		select {
		case <-pc.quit:
		case <-ctx.Done():
		case <-pc.wake:
		}
	}
}

func (pc *PartitionConsumer) setRetrying(retrying bool) {
	pc.mu.Lock()
	pc.retrying = retrying
	pc.updatePauseLocked()
	pc.mu.Unlock()
}

// updatePauseLocked pauses the partition's fetches while a batch is retried or batches pile up.
// Paused fetches keep their position: the client fetches the same records once resumed.
func (pc *PartitionConsumer) updatePauseLocked() {
	var pause bool
	switch {
	case pc.retrying:
		pause = true
	case pc.paused:
		pause = len(pc.queue) > 0
	default:
		pause = len(pc.queue) > maxWaitingBatches
	}

	if pause == pc.paused {
		return
	}

	if pause {
		pc.client.PauseFetchPartitions(pc.topicPartitions())
	} else {
		pc.client.ResumeFetchPartitions(pc.topicPartitions())
	}
	pc.paused = pause
}

func (pc *PartitionConsumer) topicPartitions() map[string][]int32 {
	return map[string][]int32{pc.topic: {pc.partition}}
}

// safely closes the quit channel only once
func (pc *PartitionConsumer) closeQuitChannel() {
	pc.atomicQuitClosing.Do(func() {
		close(pc.quit)
	})
}

// processRecordsAndCommit processes the batch until no record is left to retry, then commits it.
// It returns false, without committing, when the consumer must stop while records are pending:
// the next owner of the partition processes the batch again from the last commit.
func (pc *PartitionConsumer) processRecordsAndCommit(ctx context.Context, records []*kgo.Record) bool {
	batch := pc.newBatch(records)
	backoff := pc.backoffMin
	var committed *kgo.Record

	for round := 1; ; round++ {
		pending := pc.processRound(batch, len(records), round)
		if pending.Count == 0 {
			break
		}

		pc.setRetrying(true)
		pc.logRetry(pending, round, backoff)

		// The records before the first pending one are done: committing them keeps them from
		// being processed again if the partition moves to another consumer during the retry.
		if prefix := lastRecordBefore(records, pending.FirstOffset); prefix != nil && prefix != committed {
			pc.commit(prefix)
			committed = prefix
		}

		select {
		case <-pc.quit:
			return false
		case <-ctx.Done():
			return false
		case <-time.After(backoff):
		}

		backoff = min(2*backoff, pc.backoffMax)
	}

	pc.commit(records[len(records)-1])
	pc.setRetrying(false)
	return true
}

// processRound traces each round on its own, as a batch can be retried for hours.
func (pc *PartitionConsumer) processRound(batch RecordBatch, length int, round int) PendingRecords {
	span := tracing.StartSpan(context.Background(), "Consumer.Consume")
	defer span.End()

	span.SetAttribute("records.length", length)
	span.SetAttribute("round", round)

	return batch.Process(span.GetContext())
}

func (pc *PartitionConsumer) commit(record *kgo.Record) {
	err := pc.client.CommitRecords(context.Background(), record)
	if err != nil {
		pc.logger.Error(fmt.Sprintf("Error when committing offets to kafka. Error: %v topic: %s partition: %d offset: %d\n", err, pc.topic, pc.partition, record.Offset+1))
		utils.CaptureError(err)
	}
}

// lastRecordBefore returns the record of the batch just before offset, or nil.
func lastRecordBefore(records []*kgo.Record, offset int64) *kgo.Record {
	var last *kgo.Record
	for _, record := range records {
		if record.Offset < offset && (last == nil || record.Offset > last.Offset) {
			last = record
		}
	}
	return last
}

// logRetry logs every round. Each record is reported to Sentry by the pipeline on its first failure.
func (pc *PartitionConsumer) logRetry(pending PendingRecords, round int, backoff time.Duration) {
	pc.logger.Warn(
		"Retrying records",
		slog.String("topic", pc.topic),
		slog.Int("partition", int(pc.partition)),
		slog.Int("records", pending.Count),
		slog.Int64("first_offset", pending.FirstOffset),
		slog.Int64("last_offset", pending.LastOffset),
		slog.Any("error_codes", pending.ErrorCodes),
		slog.String("error", pending.Err.Error()),
		slog.Int("round", round),
		slog.Duration("backoff", backoff),
	)
}

func (cg *ConsumerGroup) assigned(ctx context.Context, cl *kgo.Client, assigned map[string][]int32) {
	for topic, partitions := range assigned {
		for _, partition := range partitions {
			pc := newPartitionConsumer(cl, cg.logger, topic, partition, cg.newBatch)
			cg.consumers[TopicPartition{topic: topic, partition: partition}] = pc
			go pc.consume(ctx)
		}
	}
}

func (cg *ConsumerGroup) lost(_ context.Context, _ *kgo.Client, lost map[string][]int32) {
	errgroup := errgroup.Group{}
	defer errgroup.Wait()

	for topic, partitions := range lost {
		for _, partition := range partitions {
			tp := TopicPartition{topic: topic, partition: partition}
			pc := cg.consumers[tp]
			delete(cg.consumers, tp)
			pc.closeQuitChannel()

			pc.logger.Info(fmt.Sprintf("waiting for work to finish topic %s partition %d\n", topic, partition))
			errgroup.Go(func() error {
				<-pc.done
				return nil
			})
		}
	}
}

func (cg *ConsumerGroup) poll(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			cg.logger.Info("Consumer group stopped")
			return

		default:
			if ok := cg.pollRecords(ctx); !ok {
				return
			}
		}
	}
}

func (cg *ConsumerGroup) pollRecords(ctx context.Context) bool {
	fetches := cg.client.PollRecords(ctx, 10000)
	if fetches.IsClientClosed() {
		cg.logger.Info("client closed")
		return false
	}

	hasContextError := false
	fetches.EachError(func(_ string, _ int32, err error) {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			hasContextError = true
			return
		}

		// Fetch errors are transient: franz-go's group management already
		// retries them with backoff (a broker restart or a DNS blip surfaces
		// here, then the client rejoins on its own). Panicking here crashed
		// the process without closing the client, so no LeaveGroup was sent
		// and a restarted member stalled on the dead member's session
		// timeout (#911). Report the error and keep polling instead; the
		// next poll fetches the partition again.
		cg.logger.Error("Fetch error", slog.String("error", err.Error()))
		utils.CaptureError(err)
	})

	if hasContextError || ctx.Err() != nil {
		// Context was canceled before fetching records of while checking for errors
		return false
	}

	fetches.EachPartition(func(p kgo.FetchTopicPartition) {
		tp := TopicPartition{p.Topic, p.Partition}
		if consumer, exists := cg.consumers[tp]; exists && len(p.Records) > 0 {
			consumer.enqueue(p.Records)
		}
	})

	cg.client.AllowRebalance()
	return true
}

func (cg *ConsumerGroup) gracefulShutdown() {
	errgroup := errgroup.Group{}

	for topicPartition, partitionConsumer := range cg.consumers {
		errgroup.Go(func() error {
			cg.logger.Info("Shuting down partion consumer",
				slog.String("topic", topicPartition.topic),
				slog.Int("partition", int(topicPartition.partition)),
			)

			partitionConsumer.closeQuitChannel()
			<-partitionConsumer.done
			return nil
		})
	}

	_ = errgroup.Wait()
	cg.client.Close()
}

func NewConsumerGroup(serverConfig ServerConfig, cfg *ConsumerGroupConfig) (*ConsumerGroup, error) {
	logger := slog.New(utils.NewLevelHandler(slog.LevelInfo, slog.Default().Handler())).
		With("kafka-topic-consumer", cfg.Topic)

	cg := &ConsumerGroup{
		consumers: make(map[TopicPartition]*PartitionConsumer),
		newBatch:  cfg.NewBatch,
		logger:    logger,
	}

	cgName := fmt.Sprintf("%s_%s", cfg.ConsumerGroup, cfg.Topic)
	opts := []kgo.Opt{
		kgo.ConsumerGroup(cgName),
		kgo.ConsumeTopics(cfg.Topic),
		kgo.OnPartitionsAssigned(cg.assigned),
		kgo.OnPartitionsLost(cg.lost),
		kgo.OnPartitionsRevoked(cg.lost),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
	}

	kcl, err := NewKafkaClient(serverConfig, opts)
	if err != nil {
		return nil, err
	}

	if err = kcl.Ping(context.Background()); err != nil {
		return nil, err
	}

	cg.client = kcl
	return cg, nil
}

func (cg *ConsumerGroup) Start(ctx context.Context) {
	go func() {
		cg.poll(ctx)
	}()

	<-ctx.Done()
	cg.logger.Info("Gracefully shutting down consumer group")

	cg.gracefulShutdown()

	cg.logger.Info("Consumer group shutdown is complete")
}
