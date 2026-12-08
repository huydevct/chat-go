package notifications

import (
	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/models"
)

// Index lists the mock push notifications sent to the caller, newest first.
func Index(r *web.Request) *web.Response {
	notifications, err := db.Select[models.PushNotification](r,
		"select * from push_notifications where user_id = ? order by id desc limit 50", r.User[models.User]().ID)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(map[string]any{"notifications": notifications})
}
