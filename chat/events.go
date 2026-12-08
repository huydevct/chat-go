package chat

import "app/models"

// Topic is the Kafka topic (and outbox topic) carrying every stored message.
const Topic = "chat.messages"

const EventMessageCreated = "message.created"

// Event is the outbox payload. It is written in the same transaction as the
// message (transactional outbox), so a message exists iff its event exists.
type Event struct {
	Type    string         `json:"type"`
	Message models.Message `json:"message"`
	// Extra recipients beyond the conversation's current members, such as the
	// member a "removed" system message is about.
	Extra []int64 `json:"extra,omitempty"`
}
