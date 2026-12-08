package profiles

import (
	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/models"
)

func Show(r *web.Request) *web.Response {
	user, err := db.SelectOne[models.User](r, "select * from users where id = ?", r.User[models.User]().ID)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(user)
}
