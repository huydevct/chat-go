package refreshes

import (
	"errors"
	"net/http"

	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/services"
	"app/tokens"
)

type Refresh struct {
	RefreshToken string `json:"refresh_token"`
}

func (f *Refresh) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.RefreshToken, rule.Required))
}

func Store(r *web.Request) *web.Response {
	form, err := r.Validate[Refresh]()
	if err != nil {
		return web.Fail(err)
	}

	pair, err := services.From(r).Tokens.Rotate(r, form.RefreshToken)
	if errors.Is(err, tokens.ErrInvalidToken) || errors.Is(err, tokens.ErrRefreshExpired) || errors.Is(err, tokens.ErrRefreshReused) {
		return web.Abortf(http.StatusUnauthorized, "The refresh token is invalid, expired or already used.")
	}
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(map[string]any{"tokens": pair})
}
