// Package authn authenticates API requests and WebSocket upgrades with the
// access tokens from app/tokens.
package authn

import (
	"go.laravel.com/auth"
	"go.laravel.com/date"
	"go.laravel.com/middleware"
	"go.laravel.com/web"

	"app/models"
	"app/services"
)

// User is a request guard for auth.Via. The token is self-contained, so a
// request needs no database lookup to know who sent it.
func User(r *web.Request) (*models.User, error) {
	token := r.BearerToken()
	if token == "" {
		return nil, nil
	}

	claims, err := services.From(r).Tokens.Parse(token, date.Now(r))
	if err != nil {
		return nil, nil
	}

	return &models.User{ID: claims.UserID, Name: claims.Name}, nil
}

// Required lets only requests with a valid access token through; the rest get 401.
var Required = auth.Via(User)

// ThrottleAuth limits register/login/refresh per client IP to
// AUTH_THROTTLE_PER_MINUTE (services), against password guessing. Load
// tests raise it.
type ThrottleAuth struct{}

func (ThrottleAuth) Handle(r *web.Request, next web.Next) *web.Response {
	return middleware.ThrottlePerMinute(services.From(r).AuthPerMinute).WithBucket("auth").Handle(r, next)
}
