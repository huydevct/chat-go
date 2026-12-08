package routes

import (
	"go.laravel.com/config"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"app/authn"
	"app/chat"
	"app/handlers/conversations"
	"app/handlers/logins"
	"app/handlers/members"
	"app/handlers/messages"
	"app/handlers/notifications"
	"app/handlers/presences"
	"app/handlers/profiles"
	"app/handlers/reads"
	"app/handlers/refreshes"
	"app/handlers/registrations"
	"app/handlers/syncs"
)

func API(route *routing.Router, cfg *config.Config) {
	route.Prefix("/auth").Middleware(authn.ThrottleAuth{}).Group(func(route *routing.Router) {
		route.Post("/register", registrations.Store)
		route.Post("/login", logins.Store)
		route.Post("/refresh", refreshes.Store)
	})

	route.Middleware(authn.Required).Group(func(route *routing.Router) {
		route.Get("/me", profiles.Show)
		route.Get("/users/{user}/presence", presences.Show)
		route.Get("/notifications", notifications.Index)
		route.Post("/sync", syncs.Store)

		route.Get("/conversations", conversations.Index)
		// A group is created with up to chat.MaxGroupMembers ids in one body,
		// past the default limit of 1,000 JSON fields...
		route.Post("/conversations", conversations.Store).Limits(web.Limits{Fields: chat.MaxGroupMembers + 16})
		route.Get("/conversations/{conversation}", conversations.Show)

		route.Get("/conversations/{conversation}/messages", messages.Index)
		route.Post("/conversations/{conversation}/messages", messages.Store).
			Middleware(middleware.ThrottlePerMinute(600).WithBucket("send"))

		route.Get("/conversations/{conversation}/members", members.Index)
		route.Post("/conversations/{conversation}/members", members.Store)
		route.Delete("/conversations/{conversation}/members/{user}", members.Destroy)

		route.Put("/conversations/{conversation}/read", reads.Update)
	})
}
