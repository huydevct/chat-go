package models

import "time"

const (
	KindDirect = "direct"
	KindGroup  = "group"

	RoleMember = "member"
	RoleAdmin  = "admin"

	MessageText   = "text"
	MessageSystem = "system"
)

type Conversation struct {
	ID          int64     `json:"id"`
	Kind        string    `json:"kind"`
	Title       *string   `json:"title"`
	DirectKey   *string   `json:"-"`
	LastSeq     int64     `json:"last_seq" db:",default"`
	MemberCount int       `json:"member_count" db:",default"`
	CreatedBy   *int64    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type ConversationMember struct {
	ConversationID   int64      `json:"conversation_id"`
	UserID           int64      `json:"user_id"`
	Role             string     `json:"role"`
	JoinedSeq        int64      `json:"joined_seq"`
	LastDeliveredSeq int64      `json:"last_delivered_seq"`
	LastReadSeq      int64      `json:"last_read_seq"`
	LeftAt           *time.Time `json:"left_at"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// Message is identified by (ConversationID, Seq): seq is dense and strictly
// increasing inside a conversation, which is what clients sync against.
type Message struct {
	ConversationID int64     `json:"conversation_id"`
	Seq            int64     `json:"seq"`
	SenderID       *int64    `json:"sender_id"`
	ClientMsgID    *string   `json:"client_msg_id"`
	Kind           string    `json:"kind"`
	Body           string    `json:"body"`
	CreatedAt      time.Time `json:"created_at"`
}

type PushNotification struct {
	ID             int64     `json:"id"`
	UserID         int64     `json:"user_id"`
	ConversationID int64     `json:"conversation_id"`
	UnreadCount    int       `json:"unread_count"`
	UpToSeq        int64     `json:"up_to_seq"`
	Title          string    `json:"title"`
	Body           string    `json:"body"`
	CreatedAt      time.Time `json:"created_at"`
}
