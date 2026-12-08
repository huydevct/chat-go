package conversations

import (
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/chat"
	"app/models"
)

type NewConversation struct {
	Kind      string  `json:"kind"`
	UserID    int64   `json:"user_id"`
	Title     string  `json:"title"`
	MemberIDs []int64 `json:"member_ids"`
}

func (f *NewConversation) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Kind, rule.Required, rule.In(models.KindDirect, models.KindGroup)),
		rule.Field(&f.UserID, rule.When(f.Kind == models.KindDirect, rule.Required, rule.Min(1))),
		rule.Field(&f.Title, rule.When(f.Kind == models.KindGroup, rule.Required), rule.Max(255)),
		rule.Field(&f.MemberIDs, rule.Max(chat.MaxGroupMembers)),
	)
}

func Index(r *web.Request) *web.Response {
	conversations, err := chat.ListConversations(r, r.User[models.User]().ID)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(map[string]any{"conversations": conversations})
}

func Store(r *web.Request) *web.Response {
	form, err := r.Validate[NewConversation]()
	if err != nil {
		return web.Fail(err)
	}
	userID := r.User[models.User]().ID

	var conversation models.Conversation
	if form.Kind == models.KindDirect {
		conversation, err = chat.CreateDirect(r, userID, form.UserID)
	} else {
		conversation, err = chat.CreateGroup(r, userID, form.Title, form.MemberIDs)
	}
	if err != nil {
		return web.Fail(err)
	}

	summary, err := chat.ShowConversation(r, userID, conversation.ID)
	if err != nil {
		return web.Fail(err)
	}

	return web.Created(summary)
}

func Show(r *web.Request) *web.Response {
	id, err := r.PathInt("conversation")
	if err != nil {
		return web.Fail(err)
	}

	summary, err := chat.ShowConversation(r, r.User[models.User]().ID, id)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(summary)
}
