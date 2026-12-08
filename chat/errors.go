package chat

import "net/http"

// Error is a domain error with a stable machine-readable code. Laravel uses
// StatusCode for HTTP responses; the gateway sends Code in "error" frames.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string   { return e.Message }
func (e *Error) StatusCode() int { return e.Status }

var (
	ErrConversationNotFound = &Error{http.StatusNotFound, "conversation_not_found", "Conversation not found."}
	ErrUserNotFound         = &Error{http.StatusNotFound, "user_not_found", "User not found."}
	ErrNotAdmin             = &Error{http.StatusForbidden, "not_admin", "Only group admins may do that."}
	ErrNotGroup             = &Error{http.StatusUnprocessableEntity, "not_group", "Direct conversations have fixed members."}
	ErrEmptyBody            = &Error{http.StatusUnprocessableEntity, "empty_body", "Message body is required."}
	ErrBodyTooLarge         = &Error{http.StatusRequestEntityTooLarge, "body_too_large", "Message body is too large."}
	ErrInvalidClientMsgID   = &Error{http.StatusUnprocessableEntity, "invalid_client_msg_id", "client_msg_id must be a UUID."}
	ErrSelfConversation     = &Error{http.StatusUnprocessableEntity, "self_conversation", "You cannot start a conversation with yourself."}
	ErrGroupTooLarge        = &Error{http.StatusUnprocessableEntity, "group_too_large", "The group has too many members."}
)
