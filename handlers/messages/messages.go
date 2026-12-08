package messages

import (
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/chat"
	"app/models"
)

type PageQuery struct {
	AfterSeq  *int64 `json:"after_seq"`
	BeforeSeq *int64 `json:"before_seq"`
	Limit     int    `json:"limit"`
}

// Index serves both directions of the message log: after_seq syncs forward
// (what a reconnecting client asks for), before_seq pages back through
// history. With neither, it returns the latest page.
func Index(r *web.Request) *web.Response {
	id, err := r.PathInt("conversation")
	if err != nil {
		return web.Fail(err)
	}
	query, err := r.Query[PageQuery]()
	if err != nil {
		return web.Fail(err)
	}
	userID := r.User[models.User]().ID

	var page chat.Page
	switch {
	case query.AfterSeq != nil:
		page, err = chat.MessagesAfter(r, userID, id, *query.AfterSeq, query.Limit)
	case query.BeforeSeq != nil:
		page, err = chat.MessagesBefore(r, userID, id, *query.BeforeSeq, query.Limit)
	default:
		page, err = chat.MessagesBefore(r, userID, id, 1<<62, query.Limit)
	}
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(page)
}

type NewMessage struct {
	ClientMsgID string `json:"client_msg_id"`
	Body        string `json:"body"`
}

func (f *NewMessage) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.ClientMsgID, rule.Required, rule.UUID),
		rule.Field(&f.Body, rule.Required, rule.Max(chat.MaxBodyBytes)),
	)
}

// Store is the HTTP twin of the WebSocket "send" frame, for clients that
// can't hold a socket open. It is idempotent on client_msg_id: a replay
// answers 200 with the original message instead of 201.
func Store(r *web.Request) *web.Response {
	id, err := r.PathInt("conversation")
	if err != nil {
		return web.Fail(err)
	}
	form, err := r.Validate[NewMessage]()
	if err != nil {
		return web.Fail(err)
	}

	sent, err := chat.SendMessage(r, chat.Send{
		ConversationID: id,
		SenderID:       r.User[models.User]().ID,
		ClientMsgID:    form.ClientMsgID,
		Body:           form.Body,
	})
	if err != nil {
		return web.Fail(err)
	}

	body := map[string]any{"message": sent.Message, "duplicate": sent.Duplicate}
	if sent.Duplicate {
		return web.JSON(body)
	}

	return web.Created(body)
}
