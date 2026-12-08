// Package metrics holds the Prometheus metrics every process exports. The
// names are what docs/observability.md, the Grafana dashboard and the SLO
// alerts refer to.
package metrics

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var latencyBuckets = []float64{.001, .0025, .005, .01, .025, .05, .075, .1, .15, .25, .5, 1, 2.5, 5}

var (
	Connections = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "chat_ws_connections", Help: "Open WebSocket connections on this gateway node.",
	})
	ConnectionsTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "chat_ws_connections_total", Help: "WebSocket connections accepted.",
	})
	Disconnects = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "chat_ws_disconnects_total", Help: "WebSocket connections closed, by reason.",
	}, []string{"reason"})
	FramesIn = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "chat_ws_frames_in_total", Help: "Frames received from clients, by type.",
	}, []string{"type"})
	MessagesStored = promauto.NewCounter(prometheus.CounterOpts{
		Name: "chat_messages_stored_total", Help: "Messages persisted (first copy only).",
	})
	MessagesDuplicate = promauto.NewCounter(prometheus.CounterOpts{
		Name: "chat_messages_duplicate_total", Help: "Sends answered with an existing message (client_msg_id replay).",
	})
	SendErrors = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "chat_send_errors_total", Help: "Sends that failed, by error code.",
	}, []string{"code"})
	SendDuration = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "chat_send_duration_seconds", Help: "Time to persist a message (send frame to server ack).", Buckets: latencyBuckets,
	})
	DeliveryLatency = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "chat_message_delivery_latency_seconds", Help: "From message persisted to written on the recipient's socket.", Buckets: latencyBuckets,
	})
	Delivered = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "chat_frames_delivered_total", Help: "Frames written to client sockets, by type.",
	}, []string{"type"})
	OutboxPublished = promauto.NewCounter(prometheus.CounterOpts{
		Name: "chat_outbox_published_total", Help: "Outbox rows relayed.",
	})
	OutboxLag = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "chat_outbox_lag_seconds", Help: "From outbox row written to relayed.", Buckets: latencyBuckets,
	})
	FanoutEvents = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "chat_fanout_events_total", Help: "Events fanned out, by strategy (push|pull).",
	}, []string{"strategy"})
	FanoutRecipients = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "chat_fanout_recipients_total", Help: "Recipients reached by fan-out, by state (online|offline).",
	}, []string{"state"})
	FanoutDuration = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "chat_fanout_duration_seconds", Help: "Time to fan out one event.", Buckets: latencyBuckets,
	})
	PushNotifications = promauto.NewCounter(prometheus.CounterOpts{
		Name: "chat_push_notifications_total", Help: "Push notifications sent (mock).",
	})
)

func Handler() http.Handler { return promhttp.Handler() }

var serveOnce sync.Once

// ServeOnce is Serve for code that may run more than once per process, like
// the server tick that starts the gateway's metrics listener.
func ServeOnce(ctx context.Context, addr string) {
	serveOnce.Do(func() { Serve(context.WithoutCancel(ctx), addr) })
}

// Serve exposes /metrics on addr until ctx ends. Console commands such as
// fanout:work use it, since they have no HTTP server of their own.
func Serve(ctx context.Context, addr string) {
	if addr == "" {
		return
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", Handler())
	server := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("metrics server stopped", "err", err)
		}
	}()
}
