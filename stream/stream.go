// Package stream wraps the Kafka (Redpanda) client: producing the outbox
// rows and consuming them in fanout:work. Records are keyed by conversation
// id, so one conversation always lands on one partition, in order.
package stream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"

	"app/outbox"
)

type Config struct {
	Brokers    []string
	Topic      string
	Group      string
	Partitions int32
	Replicas   int16
}

func NewProducer(cfg Config) (*kgo.Client, error) {
	return kgo.NewClient(
		kgo.SeedBrokers(cfg.Brokers...),
		kgo.DefaultProduceTopic(cfg.Topic),
		kgo.RequiredAcks(kgo.AllISRAcks()),
		kgo.ProducerLinger(time.Millisecond),
		kgo.ProducerBatchCompression(kgo.Lz4Compression()),
	)
}

// EnsureTopic creates the topic if it doesn't exist yet.
func EnsureTopic(ctx context.Context, client *kgo.Client, cfg Config) error {
	admin := kadm.NewClient(client)
	responses, err := admin.CreateTopics(ctx, cfg.Partitions, cfg.Replicas, nil, cfg.Topic)
	if err != nil {
		return err
	}
	for _, response := range responses {
		if response.Err != nil && !errors.Is(response.Err, kerr.TopicAlreadyExists) {
			return fmt.Errorf("create topic %s: %w", response.Topic, response.Err)
		}
	}

	return nil
}

// Sink produces outbox rows and waits until every one is acknowledged.
func Sink(client *kgo.Client) outbox.Sink {
	return func(ctx context.Context, rows []outbox.Row) error {
		records := make([]*kgo.Record, len(rows))
		for i, row := range rows {
			records[i] = &kgo.Record{Topic: row.Topic, Key: []byte(row.Key), Value: []byte(row.Payload)}
		}

		return client.ProduceSync(ctx, records...).FirstErr()
	}
}

// Consume runs handle for every record, one goroutine per partition and in
// order within a partition. A record's offset is marked only after handle
// succeeds, and only marked offsets are committed (every second, and when a
// partition is revoked), so a crash or rebalance replays rather than skips:
// at-least-once. A handler error is retried with backoff, never skipped,
// unless it is a PermanentError (a malformed record).
func Consume(ctx context.Context, cfg Config, handle func(ctx context.Context, record *kgo.Record) error) error {
	client, err := kgo.NewClient(
		kgo.SeedBrokers(cfg.Brokers...),
		kgo.ConsumerGroup(cfg.Group),
		kgo.ConsumeTopics(cfg.Topic),
		kgo.AutoCommitMarks(),
		kgo.AutoCommitInterval(time.Second),
		kgo.SessionTimeout(10*time.Second),
		kgo.RebalanceTimeout(20*time.Second),
		kgo.FetchMaxWait(100*time.Millisecond),
		// A new group starts at the beginning: replaying is harmless (clients
		// drop seqs they hold), skipping would leave messages unannounced.
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.OnPartitionsAssigned(func(ctx context.Context, _ *kgo.Client, assigned map[string][]int32) {
			slog.InfoContext(ctx, "partitions assigned", "partitions", assigned)
		}),
		kgo.OnPartitionsRevoked(func(ctx context.Context, c *kgo.Client, revoked map[string][]int32) {
			slog.InfoContext(ctx, "partitions revoked", "partitions", revoked)
			if err := c.CommitMarkedOffsets(ctx); err != nil {
				slog.WarnContext(ctx, "commit on revoke", "err", err)
			}
		}),
		kgo.OnPartitionsLost(func(ctx context.Context, _ *kgo.Client, lost map[string][]int32) {
			slog.WarnContext(ctx, "partitions lost", "partitions", lost)
		}),
	)
	if err != nil {
		return err
	}
	defer shutdown(ctx, client)

	for {
		fetches := client.PollRecords(ctx, 2000)
		if ctx.Err() != nil {
			return nil
		}
		fetches.EachError(func(topic string, partition int32, err error) {
			slog.WarnContext(ctx, "fetch", "topic", topic, "partition", partition, "err", err)
		})

		var wg sync.WaitGroup
		fetches.EachPartition(func(p kgo.FetchTopicPartition) {
			wg.Go(func() {
				for _, record := range p.Records {
					if !handleWithRetry(ctx, record, handle) {
						return
					}
					client.MarkCommitRecords(record)
				}
			})
		})
		wg.Wait()
	}
}

// shutdown commits what was handled and leaves the group, within 5s. Close
// leaves the group again with no deadline and can wait on a stuck rebalance
// forever, so it gets the same budget; the broker drops a member that left
// uncleanly after SessionTimeout.
func shutdown(ctx context.Context, client *kgo.Client) {
	leave, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	if err := client.CommitMarkedOffsets(leave); err != nil {
		slog.Warn("final commit", "err", err)
	}
	_ = client.LeaveGroupContext(leave)

	closed := make(chan struct{})
	go func() { client.Close(); close(closed) }()
	select {
	case <-closed:
	case <-leave.Done():
		slog.Warn("kafka client did not close in time; exiting anyway")
	}
}

// handleWithRetry reports whether the record is done (handled, or skipped
// as permanent); false means the context ended first.
func handleWithRetry(ctx context.Context, record *kgo.Record, handle func(context.Context, *kgo.Record) error) bool {
	backoff := 50 * time.Millisecond
	for {
		err := handle(ctx, record)
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		var permanent *PermanentError
		if errors.As(err, &permanent) {
			slog.ErrorContext(ctx, "skipping record", "partition", record.Partition, "offset", record.Offset, "err", err)
			return true
		}
		slog.WarnContext(ctx, "handle record, retrying", "partition", record.Partition, "offset", record.Offset, "err", err)

		select {
		case <-ctx.Done():
			return false
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 5*time.Second)
	}
}

// PermanentError marks a record that can never succeed (malformed payload).
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }
