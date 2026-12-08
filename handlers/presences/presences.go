package presences

import (
	"go.laravel.com/redis"
	"go.laravel.com/web"

	"app/realtime"
)

func Show(r *web.Request) *web.Response {
	id, err := r.PathInt("user")
	if err != nil {
		return web.Fail(err)
	}

	presence, err := realtime.PresenceOf(r, redis.From(r), id)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(presence)
}
