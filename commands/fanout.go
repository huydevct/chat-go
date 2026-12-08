package commands

import (
	"context"
	"encoding/json"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.laravel.com/console"

	"app/chat"
	"app/fanout"
	"app/metrics"
	"app/services"
	"app/stream"
)

// WorkFanout consumes chat.messages and delivers each message to the
// gateways of its members. Scale it up to the topic's partition count.
type WorkFanout struct{}

func (*WorkFanout) Name() string        { return "fanout:work" }
func (*WorkFanout) Description() string { return "Consume stored messages from Kafka and fan them out" }
func (*WorkFanout) LongRunning() bool   { return true }

func (*WorkFanout) Run(ctx context.Context, out *console.Console) error {
	svc := services.From(ctx)
	metrics.Serve(ctx, svc.MetricsAddr)
	out.Infof("Consuming %s as group %s.", svc.Stream.Topic, svc.Stream.Group)

	return stream.Consume(ctx, svc.Stream, func(ctx context.Context, record *kgo.Record) error {
		var event chat.Event
		if err := json.Unmarshal(record.Value, &event); err != nil {
			return &stream.PermanentError{Err: err}
		}

		return fanout.Deliver(ctx, svc.Fanout, event)
	})
}

// CreateTopic creates the Kafka topic with the configured partitions.
type CreateTopic struct{}

func (*CreateTopic) Name() string        { return "kafka:topic" }
func (*CreateTopic) Description() string { return "Create the chat.messages topic if it is missing" }

func (*CreateTopic) Run(ctx context.Context, out *console.Console) error {
	svc := services.From(ctx)
	client, err := stream.NewProducer(svc.Stream)
	if err != nil {
		return err
	}
	defer client.Close()

	if err := stream.EnsureTopic(ctx, client, svc.Stream); err != nil {
		return err
	}
	out.Successf("Topic %s is ready (%d partitions).", svc.Stream.Topic, svc.Stream.Partitions)

	return nil
}
