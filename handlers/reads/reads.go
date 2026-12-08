package reads

import (
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/chat"
	"app/models"
)

type Read struct {
	Seq int64 `json:"seq"`
}

func (f *Read) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Seq, rule.Required, rule.Min(1)))
}

// Update moves the caller's read watermark ("seen up to seq").
func Update(r *web.Request) *web.Response {
	id, err := r.PathInt("conversation")
	if err != nil {
		return web.Fail(err)
	}
	form, err := r.Validate[Read]()
	if err != nil {
		return web.Fail(err)
	}

	watermark, _, err := chat.MarkRead(r, r.User[models.User]().ID, id, form.Seq)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(watermark)
}
