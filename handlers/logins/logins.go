package logins

import (
	"net/http"

	"go.laravel.com/db"
	"go.laravel.com/hash"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
	"app/services"
)

type Credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (f *Credentials) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Email, rule.Required, rule.Email),
		rule.Field(&f.Password, rule.Required),
	)
}

func Store(r *web.Request) *web.Response {
	form, err := r.Validate[Credentials]()
	if err != nil {
		return web.Fail(err)
	}

	user, err := db.SelectOne[models.User](r, "select * from users where email = ?", form.Email)
	if err != nil && !db.IsNotFound(err) {
		return web.Fail(err)
	}
	if err != nil || !hash.Check(form.Password, user.Password) {
		return web.Abortf(http.StatusUnauthorized, "These credentials do not match our records.")
	}

	pair, err := services.From(r).Tokens.Issue(r, user.ID, user.Name)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(map[string]any{"user": user, "tokens": pair})
}
