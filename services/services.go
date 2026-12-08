package services

import (
	"context"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"

	"app/fanout"
	"app/realtime"
	"app/stream"
	"app/tokens"
)

type Services struct {
	Tokens *tokens.Issuer
	Hub    *realtime.Hub
	Fanout fanout.Config
	Stream stream.Config
	// FanoutDriver picks how outbox:relay moves messages on: "kafka" (to
	// Redpanda, consumed by fanout:work) or "direct" (fan out in the relay).
	FanoutDriver string
	MetricsAddr  string
	// AuthPerMinute caps register/login/refresh calls per IP per minute.
	AuthPerMinute int
}

func New(env *config.Env, app *laravel.App) Services {
	secret := env.String("JWT_SECRET", "")
	if secret == "" {
		secret = env.String("APP_KEY", "")
	}

	return Services{
		Tokens: tokens.NewIssuer(secret,
			env.Value("JWT_ACCESS_TTL", 15*time.Minute, time.ParseDuration),
			env.Value("JWT_REFRESH_TTL", 30*24*time.Hour, time.ParseDuration),
		),
		Hub: realtime.NewHub(realtime.Config{
			NodeID:             env.String("NODE_ID", env.String("POD_NAME", "")),
			SendBuffer:         env.Int("WS_SEND_BUFFER", 256),
			OriginPatterns:     env.List("WS_ALLOWED_ORIGINS"),
			Compression:        env.Bool("WS_COMPRESSION", false),
			SendRate:           float64(env.Int("WS_SEND_RATE", 20)),
			SendBurst:          env.Int("WS_SEND_BURST", 40),
			ReceiptFanoutLimit: env.Int("RECEIPT_FANOUT_LIMIT", 100),
			ReceiptFlush:       env.Value("RECEIPT_FLUSH", time.Second, time.ParseDuration),
			DrainWindow:        env.Value("WS_DRAIN_WINDOW", 5*time.Second, time.ParseDuration),
		}),
		Fanout: fanout.Config{
			BigGroupThreshold: env.Int("FANOUT_BIG_GROUP", 500),
			PushDelay:         env.Value("PUSH_DELAY", 5*time.Second, time.ParseDuration),
		},
		Stream: stream.Config{
			Brokers:    listOr(env.List("KAFKA_BROKERS"), "127.0.0.1:19192"),
			Topic:      env.String("KAFKA_TOPIC", "chat.messages"),
			Group:      env.String("KAFKA_GROUP", "fanout"),
			Partitions: int32(env.Int("KAFKA_PARTITIONS", 12)),
			Replicas:   int16(env.Int("KAFKA_REPLICAS", 1)),
		},
		FanoutDriver:  env.String("FANOUT_DRIVER", "kafka"),
		MetricsAddr:   env.String("METRICS_ADDR", ":9100"),
		AuthPerMinute: env.Int("AUTH_THROTTLE_PER_MINUTE", 20),
	}
}

func From(ctx context.Context) *Services {
	return laravel.ServicesOf[*Services](ctx)
}

func listOr(values []string, fallback ...string) []string {
	if len(values) == 0 {
		return fallback
	}

	return values
}
