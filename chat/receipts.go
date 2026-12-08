package chat

import (
	"context"

	"go.laravel.com/date"
	"go.laravel.com/db"
)

const (
	ReceiptDelivered = "delivered"
	ReceiptRead      = "read"
)

// Watermark is a receipt: "user has received/read everything up to Seq".
// One row per (user, conversation) replaces a status per message.
type Watermark struct {
	ConversationID   int64 `json:"conversation_id"`
	UserID           int64 `json:"user_id"`
	LastDeliveredSeq int64 `json:"last_delivered_seq"`
	LastReadSeq      int64 `json:"last_read_seq"`
}

// MarkDelivered moves the delivered watermark forward (never back, never past
// the conversation's last seq). changed is false when nothing moved, so the
// caller can skip telling the other members.
func MarkDelivered(ctx context.Context, userID, conversationID, seq int64) (Watermark, bool, error) {
	return mark(ctx, `
		update conversation_members m
		set last_delivered_seq = least(?, c.last_seq), updated_at = ?
		from conversations c
		where c.id = m.conversation_id and m.conversation_id = ? and m.user_id = ? and m.left_at is null
			and m.last_delivered_seq < least(?, c.last_seq)
		returning m.conversation_id, m.user_id, m.last_delivered_seq, m.last_read_seq`,
		userID, conversationID, seq, date.Now(ctx), conversationID, userID, seq)
}

// MarkRead moves the read watermark forward. Reading implies delivery, so the
// delivered watermark moves along with it.
func MarkRead(ctx context.Context, userID, conversationID, seq int64) (Watermark, bool, error) {
	return mark(ctx, `
		update conversation_members m
		set last_read_seq = least(?, c.last_seq),
			last_delivered_seq = greatest(m.last_delivered_seq, least(?, c.last_seq)),
			updated_at = ?
		from conversations c
		where c.id = m.conversation_id and m.conversation_id = ? and m.user_id = ? and m.left_at is null
			and m.last_read_seq < least(?, c.last_seq)
		returning m.conversation_id, m.user_id, m.last_delivered_seq, m.last_read_seq`,
		userID, conversationID, seq, seq, date.Now(ctx), conversationID, userID, seq)
}

func mark(ctx context.Context, query string, userID, conversationID int64, args ...any) (Watermark, bool, error) {
	rows, err := db.Select[Watermark](ctx, query, args...)
	if err != nil {
		return Watermark{}, false, err
	}
	if len(rows) == 0 {
		member, err := activeMember(ctx, conversationID, userID)

		return Watermark{ConversationID: conversationID, UserID: userID, LastDeliveredSeq: member.LastDeliveredSeq, LastReadSeq: member.LastReadSeq}, false, err
	}

	return rows[0], true, nil
}
