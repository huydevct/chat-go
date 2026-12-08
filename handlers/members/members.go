package members

import (
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/chat"
	"app/models"
)

func Index(r *web.Request) *web.Response {
	id, err := r.PathInt("conversation")
	if err != nil {
		return web.Fail(err)
	}

	members, err := chat.Members(r, r.User[models.User]().ID, id)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(map[string]any{"members": members})
}

type NewMembers struct {
	UserIDs []int64 `json:"user_ids"`
}

func (f *NewMembers) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.UserIDs, rule.Required, rule.Max(1000)))
}

func Store(r *web.Request) *web.Response {
	id, err := r.PathInt("conversation")
	if err != nil {
		return web.Fail(err)
	}
	form, err := r.Validate[NewMembers]()
	if err != nil {
		return web.Fail(err)
	}

	if err := chat.AddMembers(r, r.User[models.User]().ID, id, form.UserIDs); err != nil {
		return web.Fail(err)
	}

	return Index(r)
}

func Destroy(r *web.Request) *web.Response {
	id, err := r.PathInt("conversation")
	if err != nil {
		return web.Fail(err)
	}
	userID, err := r.PathInt("user")
	if err != nil {
		return web.Fail(err)
	}

	if err := chat.RemoveMember(r, r.User[models.User]().ID, id, userID); err != nil {
		return web.Fail(err)
	}

	return web.NoContent()
}
