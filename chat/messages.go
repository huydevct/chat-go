package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
	"unicode/utf8"
	"uuid"

	"go.laravel.com/date"
	"go.laravel.com/db"

	"app/models"
)

const (
	MaxBodyBytes = 4000
	MaxPageSize  = 200
)

const messageColumns = "conversation_id, seq, sender_id, client_msg_id::text as client_msg_id, kind, body, created_at"

type Send struct {
	ConversationID int64
	SenderID       int64
	ClientMsgID    string
	Body           string
}

type Sent struct {
	Message models.Message
	// Duplicate is true when this client_msg_id was stored before: the
	// original message comes back instead of a second copy.
	Duplicate bool
}

// SendMessage stores a message exactly once and gives it the next seq of its
// conversation. The conversation row lock serializes every writer of one
// conversation, which makes both the dedup check and the seq dense.
func SendMessage(ctx context.Context, in Send) (Sent, error) {
	if err := validateBody(in.Body); err != nil {
		return Sent{}, err
	}
	clientID, err := uuid.Parse(in.ClientMsgID)
	if err != nil {
		return Sent{}, ErrInvalidClientMsgID
	}

	return db.TransactionValueWithAttempts(ctx, 3, func(ctx context.Context) (Sent, error) {
		lastSeq, err := db.SelectOne[int64](ctx, `
			select c.last_seq from conversations c
			join conversation_members m on m.conversation_id = c.id and m.user_id = ? and m.left_at is null
			where c.id = ? for update of c`, in.SenderID, in.ConversationID)
		if db.IsNotFound(err) {
			return Sent{}, ErrConversationNotFound
		}
		if err != nil {
			return Sent{}, err
		}

		message, stored, err := appendMessage(ctx, lastSeq+1, newMessage{
			conversationID: in.ConversationID,
			senderID:       &in.SenderID,
			clientID:       &clientID,
			kind:           models.MessageText,
			body:           in.Body,
		})
		if err != nil || stored {
			return Sent{Message: message}, err
		}

		existing, err := db.SelectOne[models.Message](ctx,
			"select "+messageColumns+" from messages where conversation_id = ? and sender_id = ? and client_msg_id = ?",
			in.ConversationID, in.SenderID, clientID)

		return Sent{Message: existing, Duplicate: true}, err
	})
}

// appendSystemMessage writes a message with no sender, such as "Ada added Bob".
func appendSystemMessage(ctx context.Context, conversationID int64, body string, extra []int64) (models.Message, error) {
	lastSeq, err := db.SelectOne[int64](ctx, "select last_seq from conversations where id = ? for update", conversationID)
	if err != nil {
		return models.Message{}, err
	}

	message, _, err := appendMessage(ctx, lastSeq+1, newMessage{
		conversationID: conversationID, kind: models.MessageSystem, body: body, extra: extra,
	})

	return message, err
}

type newMessage struct {
	conversationID int64
	senderID       *int64
	clientID       *uuid.UUID
	kind           string
	body           string
	extra          []int64
}

// appendStatement stores a message, advances the conversation, writes the
// outbox event and moves the sender's watermarks, in one round trip. The
// insert skips a (conversation, sender, client_msg_id) that already exists,
// and every other part runs only when the insert did, so a duplicate changes
// nothing and burns no seq.
const appendStatement = `
	with stored as (
		insert into messages (conversation_id, seq, sender_id, client_msg_id, kind, body, created_at)
		values (?, ?, ?, ?, ?, ?, ?)
		on conflict (conversation_id, sender_id, client_msg_id) do nothing
		returning conversation_id, seq
	), advanced as (
		update conversations set last_seq = stored.seq, updated_at = ?
		from stored where conversations.id = stored.conversation_id
	), announced as (
		insert into outbox (topic, key, payload, created_at)
		select ?, ?, ?::jsonb, ? from stored
	), own as (
		update conversation_members set last_delivered_seq = stored.seq, last_read_seq = stored.seq, updated_at = ?
		from stored where conversation_members.conversation_id = stored.conversation_id and conversation_members.user_id = ?
	)
	select count(*) from stored`

// appendMessage must run with the conversation row locked by the caller, who
// read lastSeq under that lock. stored is false when the message was a
// duplicate of one already stored.
func appendMessage(ctx context.Context, seq int64, m newMessage) (models.Message, bool, error) {
	now := date.Now(ctx).UTC().Truncate(time.Microsecond)
	message := models.Message{
		ConversationID: m.conversationID,
		Seq:            seq,
		SenderID:       m.senderID,
		Kind:           m.kind,
		Body:           m.body,
		CreatedAt:      now,
	}
	if m.clientID != nil {
		id := m.clientID.String()
		message.ClientMsgID = &id
	}

	payload, err := json.Marshal(Event{Type: EventMessageCreated, Message: message, Extra: m.extra})
	if err != nil {
		return message, false, err
	}

	var sender int64
	if m.senderID != nil {
		sender = *m.senderID
	}
	stored, err := db.SelectOne[int64](ctx, appendStatement,
		m.conversationID, seq, m.senderID, m.clientID, m.kind, m.body, now,
		now,
		Topic, strconv.FormatInt(m.conversationID, 10), string(payload), now,
		now, sender,
	)
	if err != nil {
		return message, false, fmt.Errorf("append message: %w", err)
	}

	return message, stored == 1, nil
}

type Page struct {
	Messages []models.Message `json:"messages"`
	HasMore  bool             `json:"has_more"`
}

// MessagesAfter returns the messages with seq > afterSeq, oldest first. It is
// the sync primitive: a client that knows seq N asks for everything after N.
func MessagesAfter(ctx context.Context, userID, conversationID, afterSeq int64, limit int) (Page, error) {
	member, err := activeMember(ctx, conversationID, userID)
	if err != nil {
		return Page{}, err
	}
	limit = clampLimit(limit)
	from := max(afterSeq, member.JoinedSeq)

	messages, err := db.Select[models.Message](ctx,
		"select "+messageColumns+" from messages where conversation_id = ? and seq > ? order by seq limit ?",
		conversationID, from, limit+1)
	if err != nil {
		return Page{}, err
	}

	return page(messages, limit), nil
}

// MessagesBefore returns up to limit messages with seq < beforeSeq, oldest
// first, for scrolling back through history.
func MessagesBefore(ctx context.Context, userID, conversationID, beforeSeq int64, limit int) (Page, error) {
	member, err := activeMember(ctx, conversationID, userID)
	if err != nil {
		return Page{}, err
	}
	limit = clampLimit(limit)

	messages, err := db.Select[models.Message](ctx, `
		select * from (
			select `+messageColumns+` from messages
			where conversation_id = ? and seq < ? and seq > ?
			order by seq desc limit ?
		) page order by seq`,
		conversationID, beforeSeq, member.JoinedSeq, limit+1)
	if err != nil {
		return Page{}, err
	}

	if len(messages) > limit {
		return Page{Messages: messages[1:], HasMore: true}, nil
	}

	return Page{Messages: messages}, nil
}

type Delta struct {
	ConversationID int64            `json:"conversation_id"`
	LastSeq        int64            `json:"last_seq"`
	Messages       []models.Message `json:"messages"`
	HasMore        bool             `json:"has_more"`
}

// Sync answers a reconnecting client. cursors maps conversation id to the last
// seq the client holds; conversations it doesn't list start from 0. Only
// conversations with something new come back, each with at most perConversation
// messages; the client repeats the call while any delta HasMore.
func Sync(ctx context.Context, userID int64, cursors map[int64]int64, perConversation int) ([]Delta, error) {
	type state struct {
		ConversationID int64
		LastSeq        int64
		JoinedSeq      int64
	}
	states, err := db.Select[state](ctx, `
		select m.conversation_id, c.last_seq, m.joined_seq
		from conversation_members m join conversations c on c.id = m.conversation_id
		where m.user_id = ? and m.left_at is null
		order by c.updated_at desc`, userID)
	if err != nil {
		return nil, err
	}

	var deltas []Delta
	for _, s := range states {
		from := max(cursors[s.ConversationID], s.JoinedSeq)
		if s.LastSeq <= from {
			continue
		}

		messages, err := db.Select[models.Message](ctx,
			"select "+messageColumns+" from messages where conversation_id = ? and seq > ? order by seq limit ?",
			s.ConversationID, from, clampLimit(perConversation)+1)
		if err != nil {
			return nil, err
		}
		p := page(messages, clampLimit(perConversation))
		deltas = append(deltas, Delta{ConversationID: s.ConversationID, LastSeq: s.LastSeq, Messages: p.Messages, HasMore: p.HasMore})
	}

	return deltas, nil
}

func validateBody(body string) error {
	if body == "" {
		return ErrEmptyBody
	}
	if len(body) > MaxBodyBytes || !utf8.ValidString(body) {
		return ErrBodyTooLarge
	}

	return nil
}

func clampLimit(limit int) int {
	if limit <= 0 || limit > MaxPageSize {
		return MaxPageSize
	}

	return limit
}

func page(messages []models.Message, limit int) Page {
	if messages == nil {
		messages = []models.Message{}
	}
	if len(messages) > limit {
		return Page{Messages: messages[:limit], HasMore: true}
	}

	return Page{Messages: messages}
}
