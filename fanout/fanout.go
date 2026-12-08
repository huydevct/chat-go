// Package fanout turns one stored message into frames on the sockets of
// every member. It runs in fanout:work (from Kafka) or in outbox:relay
// --sink=direct (straight from the outbox).
package fanout

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"go.laravel.com/redis"

	"app/chat"
	"app/metrics"
	"app/push"
	"app/realtime"
)

type Config struct {
	// BigGroupThreshold: above this many members, fan-out sends a
	// "new_messages up to seq N" hint and clients pull the message (ADR-4).
	BigGroupThreshold int
	// PushDelay is how long offline members' notifications wait, so a
	// burst of messages becomes one notification.
	PushDelay time.Duration
}

func (c Config) withDefaults() Config {
	if c.BigGroupThreshold <= 0 {
		c.BigGroupThreshold = 500
	}
	if c.PushDelay <= 0 {
		c.PushDelay = 5 * time.Second
	}

	return c
}

// Deliver fans out one event. It is safe to run twice for the same event
// (at-least-once from the outbox and Kafka): clients drop a seq they have.
func Deliver(ctx context.Context, cfg Config, event chat.Event) error {
	cfg = cfg.withDefaults()
	started := time.Now()
	message := event.Message

	members, err := chat.ActiveMemberIDs(ctx, message.ConversationID)
	if err != nil {
		return err
	}
	recipients := slices.Concat(members, event.Extra)
	slices.Sort(recipients)
	recipients = slices.Compact(recipients)

	frame := realtime.Frame{Type: realtime.TypeMessage, ConversationID: message.ConversationID, Seq: message.Seq, Message: &message}
	strategy := "push"
	if len(members) > cfg.BigGroupThreshold {
		frame = realtime.Frame{Type: realtime.TypeNewMessages, ConversationID: message.ConversationID, Seq: message.Seq}
		strategy = "pull"
	}

	offline, err := realtime.Publish(ctx, redis.From(ctx), recipients, frame, message.CreatedAt)
	if err != nil {
		return err
	}

	metrics.FanoutEvents.WithLabelValues(strategy).Inc()
	metrics.FanoutRecipients.WithLabelValues("online").Add(float64(len(recipients) - len(offline)))
	metrics.FanoutRecipients.WithLabelValues("offline").Add(float64(len(offline)))
	metrics.FanoutDuration.Observe(time.Since(started).Seconds())

	for _, id := range offline {
		if message.SenderID != nil && id == *message.SenderID || !slices.Contains(members, id) {
			continue
		}
		if err := push.Schedule(ctx, id, message.ConversationID, cfg.PushDelay); err != nil {
			slog.WarnContext(ctx, "schedule push", "user", id, "err", err)
		}
	}

	return nil
}
