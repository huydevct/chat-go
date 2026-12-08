package routes

import (
	"net/http"

	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"app/handlers/gateway"
)

func Web(route *routing.Router, cfg *config.Config) {
	route.Redirect("/", "/demo.html")

	route.Fallback(func(*web.Request) *web.Response {
		return web.Abort(http.StatusNotFound)
	})
}

// Bare routes skip the web group (no session, cookies or CSRF): the
// WebSocket gateway authenticates with its own token. Metrics are not here:
// every process serves them on METRICS_ADDR, a port the public never reaches.
func Bare(route *routing.Router, cfg *config.Config) {
	route.Handle("GET /ws", gateway.Connect).Timeout(0)
}
