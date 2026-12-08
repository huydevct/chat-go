// Package push notifies members who are offline when a message arrives.
// Delivery to FCM/APNs is mocked: a notification is a row in
// push_notifications plus a log line. Several messages in a short window
// become one notification ("3 new messages").
package push

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/queue"
	"go.laravel.com/redis"

	"app/metrics"
	"app/realtime"
)

func pendingKey(userID, conversationID int64) string {
	return "push:pending:" + strconv.FormatInt(userID, 10) + ":" + strconv.FormatInt(conversationID, 10)
}

// Schedule arranges one notification for (user, conversation) after delay.
// While one is pending, more messages only add to its count: the SET NX
// guard means a burst of 50 messages dispatches one job, not 50.
func Schedule(ctx context.Context, userID, conversationID int64, delay time.Duration) error {
	armed, err := redis.From(ctx).SetNX(ctx, pendingKey(userID, conversationID), 1, delay+time.Minute).Result()
	if err != nil || !armed {
		return err
	}

	_, err = queue.Delay(delay).Dispatch(ctx, NotifyOffline{UserID: userID, ConversationID: conversationID})

	return err
}

// NotifyOffline is the queued job behind Schedule.
type NotifyOffline struct {
	UserID         int64 `json:"user_id"`
	ConversationID int64 `json:"conversation_id"`
}

func (j NotifyOffline) Handle(ctx context.Context) error {
	if err := redis.From(ctx).Del(ctx, pendingKey(j.UserID, j.ConversationID)).Err(); err != nil {
		return err
	}

	presence, err := realtime.PresenceOf(ctx, redis.From(ctx), j.UserID)
	if err != nil {
		return err
	}
	if presence.Online {
		return nil
	}

	return Notify(ctx, j.UserID, j.ConversationID)
}

type unread struct {
	Count   int64
	LastSeq int64
	Title   *string
	Kind    string
}

// Notify records one notification summarizing what the user hasn't read.
func Notify(ctx context.Context, userID, conversationID int64) error {
	state, err := db.SelectOne[unread](ctx, `
		select greatest(c.last_seq - greatest(m.last_read_seq, m.joined_seq), 0) as count,
			c.last_seq, c.title, c.kind
		from conversation_members m join conversations c on c.id = m.conversation_id
		where m.conversation_id = ? and m.user_id = ? and m.left_at is null`, conversationID, userID)
	if db.IsNotFound(err) || (err == nil && state.Count == 0) {
		return nil
	}
	if err != nil {
		return err
	}

	type last struct {
		Body   string
		Sender *string
	}
	message, err := db.SelectOne[last](ctx, `
		select m.body, u.name as sender from messages m left join users u on u.id = m.sender_id
		where m.conversation_id = ? and m.seq = ?`, conversationID, state.LastSeq)
	if err != nil {
		return err
	}

	title := "New message"
	if state.Title != nil {
		title = *state.Title
	} else if message.Sender != nil {
		title = *message.Sender
	}
	body := message.Body
	if state.Count > 1 {
		body = fmt.Sprintf("%d new messages", state.Count)
	}

	_, err = db.Exec(ctx, `
		insert into push_notifications (user_id, conversation_id, unread_count, up_to_seq, title, body)
		values (?, ?, ?, ?, ?, ?)`, userID, conversationID, state.Count, state.LastSeq, title, body)
	if err != nil {
		return err
	}

	metrics.PushNotifications.Inc()
	slog.InfoContext(ctx, "push notification (mock FCM/APNs)", "user", userID, "conversation", conversationID, "title", title, "body", body)

	return nil
}
