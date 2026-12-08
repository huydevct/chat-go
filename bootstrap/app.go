package bootstrap

import (
	"context"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/postgres"

	"app/commands"
	"app/database/migrations"
	"app/database/schema"
	"app/database/seeders"
	"app/jobs"
	"app/listeners"
	"app/metrics"
	"app/routes"
	"app/services"
)

func Options() laravel.Options {
	var proxies []string

	return laravel.Options{
		// TRUSTED_PROXIES lists the load balancers (CIDRs, or "*") whose
		// X-Forwarded-For is believed, so throttles see the visitor's IP...
		Configure: func(cfg *config.Config, env *config.Env) {
			proxies = env.List("TRUSTED_PROXIES")
		},
		Middleware: func(m *laravel.Middleware, cfg *config.Config) {
			if len(proxies) > 0 {
				m.Proxies = proxies
			}
		},

		Routes: laravel.Routes{
			Web:      routes.Web,
			API:      routes.API,
			Bare:     routes.Bare,
			Channels: routes.Channels,
			Health:   "/up",
		},

		Drivers:    []db.Driver{postgres.Driver},
		Migrations: migrations.All,
		Schema:     schema.Dumps,
		Seeders:    seeders.All,

		Commands:  commands.All,
		Schedule:  commands.Schedule,
		Listeners: listeners.All,
		Jobs:      jobs.All,

		Services: laravel.BuildServices(services.New),

		Ticks: []laravel.Tick{
			{
				Name:        "gateway-heartbeat",
				Every:       5 * time.Second,
				Jitter:      time.Second,
				Immediately: true,
				When:        func(host laravel.Host) bool { return host.IsServer() },
				Run:         func(ctx context.Context) error { return services.From(ctx).Hub.Heartbeat(ctx) },
			},
			{
				Name:        "metrics-listener",
				Every:       time.Hour,
				Immediately: true,
				When:        func(host laravel.Host) bool { return host.IsServer() || host.IsWorker() },
				Run: func(ctx context.Context) error {
					metrics.ServeOnce(ctx, services.From(ctx).MetricsAddr)
					return nil
				},
			},
			{
				Name:  "gateway-repair-routes",
				Every: 30 * time.Second,
				When:  func(host laravel.Host) bool { return host.IsServer() },
				Run:   func(ctx context.Context) error { return services.From(ctx).Hub.RepairRoutes(ctx) },
			},
		},
	}
}
