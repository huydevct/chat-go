package registrations

import (
	"go.laravel.com/db"
	"go.laravel.com/hash"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
	"app/services"
)

type NewAccount struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (f *NewAccount) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required, rule.Max(255)),
		rule.Field(&f.Email, rule.Required, rule.Email, rule.Max(255)),
		rule.Field(&f.Password, rule.Required, rule.Min(8), rule.Max(72)),
	)
}

func Store(r *web.Request) *web.Response {
	form, err := r.Validate[NewAccount]()
	if err != nil {
		return web.Fail(err)
	}

	hashed, err := hash.Make(r, form.Password)
	if err != nil {
		return web.Fail(err)
	}

	user, err := db.SelectOne[models.User](r,
		"insert into users (name, email, password, created_at, updated_at) values (?, ?, ?, now(), now()) returning *",
		form.Name, form.Email, hashed)
	if db.IsUniqueViolation(err) {
		return web.Invalid("email", "That email is already registered.")
	}
	if err != nil {
		return web.Fail(err)
	}

	pair, err := services.From(r).Tokens.Issue(r, user.ID, user.Name)
	if err != nil {
		return web.Fail(err)
	}

	return web.Created(map[string]any{"user": user, "tokens": pair})
}
