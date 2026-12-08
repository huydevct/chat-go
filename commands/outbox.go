package commands

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"time"

	"go.laravel.com/console"

	"app/chat"
	"app/fanout"
	"app/metrics"
	"app/outbox"
	"app/services"
	"app/stream"
)

// RelayOutbox moves outbox rows to Kafka (or straight to fan-out). Run one
// or two (the second waits as a standby, see outbox.RelayOnce).
type RelayOutbox struct {
	sink  string
	batch int
	idle  time.Duration
}

func (*RelayOutbox) Name() string { return "outbox:relay" }
func (*RelayOutbox) Description() string {
	return "Relay outbox rows to Kafka (or fan them out directly)"
}
func (*RelayOutbox) LongRunning() bool { return true }

func (c *RelayOutbox) Flags(flags *flag.FlagSet) {
	flags.StringVar(&c.sink, "sink", "", "Where rows go: `kafka` or direct (default FANOUT_DRIVER)")
	flags.IntVar(&c.batch, "batch", 500, "Rows per batch")
	flags.DurationVar(&c.idle, "idle", 10*time.Millisecond, "Poll interval when the outbox is empty")
}

func (c *RelayOutbox) Run(ctx context.Context, out *console.Console) error {
	svc := services.From(ctx)
	metrics.Serve(ctx, svc.MetricsAddr)

	sinkName := c.sink
	if sinkName == "" {
		sinkName = svc.FanoutDriver
	}
	sink, closeSink, err := buildSink(ctx, sinkName, svc)
	if err != nil {
		return err
	}
	defer closeSink()

	out.Infof("Relaying outbox to %s.", sinkName)
	for {
		n, err := outbox.RelayOnce(ctx, sink, c.batch)
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, outbox.ErrNotLeader):
			sleep(ctx, time.Second)
		case err != nil:
			out.Errorf("relay: %v", err)
			sleep(ctx, 500*time.Millisecond)
		case n == 0:
			sleep(ctx, c.idle)
		}
	}
}

func buildSink(ctx context.Context, name string, svc *services.Services) (outbox.Sink, func(), error) {
	switch name {
	case "direct":
		return DirectSink(svc.Fanout), func() {}, nil
	case "kafka":
		client, err := stream.NewProducer(svc.Stream)
		if err != nil {
			return nil, nil, err
		}
		if err := stream.EnsureTopic(ctx, client, svc.Stream); err != nil {
			client.Close()
			return nil, nil, err
		}

		return stream.Sink(client), client.Close, nil
	}

	return nil, nil, fmt.Errorf("unknown sink %q (want kafka or direct)", name)
}

// DirectSink fans each row out in the relay itself: one process fewer and
// no Kafka hop, at the cost of fan-out scaling with a single relay.
func DirectSink(cfg fanout.Config) outbox.Sink {
	return func(ctx context.Context, rows []outbox.Row) error {
		for _, row := range rows {
			var event chat.Event
			if err := json.Unmarshal([]byte(row.Payload), &event); err != nil {
				continue
			}
			if err := fanout.Deliver(ctx, cfg, event); err != nil {
				return err
			}
		}

		return nil
	}
}

// PruneOutbox deletes relayed rows; the schedule runs it hourly.
type PruneOutbox struct {
	keep time.Duration
}

func (*PruneOutbox) Name() string        { return "outbox:prune" }
func (*PruneOutbox) Description() string { return "Delete outbox rows relayed more than --keep ago" }

func (c *PruneOutbox) Flags(flags *flag.FlagSet) {
	flags.DurationVar(&c.keep, "keep", time.Hour, "How long to keep relayed rows")
}

func (c *PruneOutbox) Run(ctx context.Context, out *console.Console) error {
	deleted, err := outbox.Prune(ctx, c.keep)
	if err != nil {
		return err
	}
	out.Successf("Deleted %d relayed outbox rows.", deleted)

	return nil
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
