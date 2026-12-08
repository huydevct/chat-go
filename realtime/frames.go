// Package realtime is the WebSocket gateway: the wire protocol, the per-node
// hub of live connections, and the Valkey routing that moves frames between
// gateway nodes. docs/protocol.md specifies the frames.
package realtime

import (
	"encoding/json"
	"time"

	"app/chat"
	"app/models"
)

// Client → server frame types.
const (
	TypeSend   = "send"
	TypeAck    = "ack"
	TypeRead   = "read"
	TypeSync   = "sync"
	TypeTyping = "typing"
	TypePing   = "ping"
)

// Server → client frame types.
const (
	TypeHello       = "hello"
	TypeSent        = "sent"
	TypeMessage     = "message"
	TypeNewMessages = "new_messages"
	TypeSyncBatch   = "sync_batch"
	TypeSyncDone    = "sync_done"
	TypeReceipt     = "receipt"
	TypePong        = "pong"
	TypeError       = "error"
	TypeReconnect   = "reconnect"
)

// Frame is every frame in both directions; each type uses a few fields.
type Frame struct {
	Type           string `json:"type"`
	ID             string `json:"id,omitempty"`
	ConversationID int64  `json:"conversation_id,omitempty"`
	ClientMsgID    string `json:"client_msg_id,omitempty"`
	Body           string `json:"body,omitempty"`
	Seq            int64  `json:"seq,omitempty"`
	UserID         int64  `json:"user_id,omitempty"`

	// sync: conversation id (as a string, since JSON keys are strings) → last seq held.
	Cursors map[string]int64 `json:"cursors,omitempty"`
	Limit   int              `json:"limit,omitempty"`

	Message   *models.Message `json:"message,omitempty"`
	Duplicate bool            `json:"duplicate,omitempty"`
	Delta     *chat.Delta     `json:"delta,omitempty"`
	Receipt   *chat.Watermark `json:"receipt,omitempty"`

	Node         string `json:"node,omitempty"`
	ConnID       string `json:"conn_id,omitempty"`
	RetryAfterMs int64  `json:"retry_after_ms,omitempty"`

	Code  string `json:"code,omitempty"`
	Error string `json:"error,omitempty"`

	SentAt *time.Time `json:"sent_at,omitempty"`
}

func encode(f Frame) []byte {
	b, err := json.Marshal(f)
	if err != nil {
		panic(err)
	}

	return b
}
