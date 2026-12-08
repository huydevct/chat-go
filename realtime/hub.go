package realtime

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"go.laravel.com/redis"

	"app/chat"
	"app/metrics"
)

type Config struct {
	// NodeID names this gateway node in the registry. It must be unique per
	// running process (the pod name in Kubernetes).
	NodeID string
	// SendBuffer is how many frames may wait for a slow client before the
	// gateway gives up on it (backpressure, ADR-8).
	SendBuffer int
	// OriginPatterns lists the browser origins allowed to connect.
	OriginPatterns []string
	Compression    bool
	PingInterval   time.Duration
	WriteTimeout   time.Duration
	// SendRate and SendBurst bound how many messages one connection may send.
	SendRate  float64
	SendBurst int
	// ReceiptFanoutLimit: conversations larger than this don't broadcast
	// delivery/read receipts live (members fetch them on demand).
	ReceiptFanoutLimit int
	ReceiptFlush       time.Duration
	// DrainWindow spreads the reconnect of every client over this long when
	// the node shuts down, so they don't stampede the other nodes.
	DrainWindow time.Duration
}

func (c Config) withDefaults() Config {
	if c.NodeID == "" {
		host, _ := os.Hostname()
		c.NodeID = fmt.Sprintf("%s-%d", host, os.Getpid())
	}
	if c.SendBuffer <= 0 {
		c.SendBuffer = 256
	}
	if c.PingInterval <= 0 {
		c.PingInterval = 30 * time.Second
	}
	if c.WriteTimeout <= 0 {
		c.WriteTimeout = 10 * time.Second
	}
	if c.SendRate <= 0 {
		c.SendRate = 20
	}
	if c.SendBurst <= 0 {
		c.SendBurst = 40
	}
	if c.ReceiptFanoutLimit <= 0 {
		c.ReceiptFanoutLimit = 100
	}
	if c.ReceiptFlush <= 0 {
		c.ReceiptFlush = time.Second
	}
	if c.DrainWindow <= 0 {
		c.DrainWindow = 5 * time.Second
	}

	return c
}

// Hub is the gateway of one node: its live connections, indexed by user, and
// its subscription to the node's Valkey channel. It is a service, so it lives
// as long as the process and is shared by every request.
type Hub struct {
	cfg Config

	mu    sync.RWMutex
	users map[int64]map[*Conn]struct{}
	count atomic.Int64

	startOnce sync.Once
	startErr  error
	ready     chan struct{}
	rdb       redis.Client

	draining atomic.Bool
	members  memberCache
}

func NewHub(cfg Config) *Hub {
	return &Hub{
		cfg:     cfg.withDefaults(),
		users:   map[int64]map[*Conn]struct{}{},
		ready:   make(chan struct{}),
		members: memberCache{entries: map[int64]memberEntry{}},
	}
}

func (h *Hub) NodeID() string     { return h.cfg.NodeID }
func (h *Hub) Connections() int64 { return h.count.Load() }
func (h *Hub) Draining() bool     { return h.draining.Load() }

// Start subscribes to the node's channel and announces the node alive. It
// runs once per process (the first connection or heartbeat triggers it) and
// keeps running until the process exits. The subscription is confirmed before
// Start returns, so no user is routed here before frames can arrive.
func (h *Hub) Start(ctx context.Context) error {
	h.startOnce.Do(func() {
		ctx := context.WithoutCancel(ctx)
		h.rdb = redis.From(ctx)

		sub := h.rdb.Subscribe(ctx, nodeChannel(h.cfg.NodeID))
		if _, err := sub.Receive(ctx); err != nil {
			h.startErr = fmt.Errorf("subscribe %s: %w", nodeChannel(h.cfg.NodeID), err)
			return
		}
		if err := h.Heartbeat(ctx); err != nil {
			h.startErr = err
			return
		}

		go h.listen(ctx, sub)
		go h.drainOnSignal()
		close(h.ready)
		slog.Info("gateway node started", "node", h.cfg.NodeID)
	})

	return h.startErr
}

// Heartbeat keeps node:alive:{node} from expiring. A node that stops
// heartbeating (crash, partition) drops out of routing within NodeTTL.
func (h *Hub) Heartbeat(ctx context.Context) error {
	if h.rdb == nil {
		return h.Start(ctx)
	}
	if h.draining.Load() {
		return nil
	}

	return h.rdb.Set(ctx, aliveKey(h.cfg.NodeID), h.count.Load(), NodeTTL).Err()
}

// RepairRoutes re-adds every local user to the registry, healing it after a
// Valkey restart or a lost write.
func (h *Hub) RepairRoutes(ctx context.Context) error {
	if h.rdb == nil {
		return nil
	}
	h.mu.RLock()
	ids := make([]int64, 0, len(h.users))
	for id := range h.users {
		ids = append(ids, id)
	}
	h.mu.RUnlock()

	for chunk := range chunks(ids, 1000) {
		_, err := h.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
			for _, id := range chunk {
				pipe.SAdd(ctx, routeKey(id), h.cfg.NodeID)
			}

			return nil
		})
		if err != nil {
			return err
		}
	}

	return nil
}

func (h *Hub) listen(ctx context.Context, sub *redis.PubSub) {
	for message := range sub.Channel(goredis.WithChannelSize(10_000)) {
		var envelope Envelope
		if err := json.Unmarshal([]byte(message.Payload), &envelope); err != nil {
			slog.Warn("bad envelope", "err", err)
			continue
		}
		h.deliverLocal(envelope)
	}
}

func (h *Hub) deliverLocal(envelope Envelope) {
	kind := frameType(envelope.Frame)

	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, id := range envelope.Users {
		for c := range h.users[id] {
			c.enqueue(outbound{data: envelope.Frame, kind: kind, createdAt: envelope.CreatedAt})
		}
	}
}

func (h *Hub) register(ctx context.Context, c *Conn) error {
	h.mu.Lock()
	conns, ok := h.users[c.userID]
	if !ok {
		conns = map[*Conn]struct{}{}
		h.users[c.userID] = conns
	}
	conns[c] = struct{}{}
	h.mu.Unlock()

	h.count.Add(1)
	metrics.Connections.Inc()
	metrics.ConnectionsTotal.Inc()

	return h.rdb.SAdd(ctx, routeKey(c.userID), h.cfg.NodeID).Err()
}

func (h *Hub) unregister(ctx context.Context, c *Conn) {
	h.mu.Lock()
	conns := h.users[c.userID]
	delete(conns, c)
	last := len(conns) == 0
	if last {
		delete(h.users, c.userID)
	}
	h.mu.Unlock()

	h.count.Add(-1)
	metrics.Connections.Dec()
	if !last {
		return
	}

	_, err := h.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.SRem(ctx, routeKey(c.userID), h.cfg.NodeID)
		pipe.Set(ctx, lastSeenKey(c.userID), time.Now().UnixMilli(), 30*24*time.Hour)

		return nil
	})
	if err != nil {
		slog.Warn("unregister route", "user", c.userID, "err", err)
	}

	// A new connection of the same user may have registered between the
	// unlock and the SREM above; put its route back...
	h.mu.RLock()
	_, again := h.users[c.userID]
	h.mu.RUnlock()
	if again {
		_ = h.rdb.SAdd(ctx, routeKey(c.userID), h.cfg.NodeID).Err()
	}
}

// Drain asks every client to reconnect elsewhere, spread over the drain
// window, then takes the node out of routing. Kubernetes sends SIGTERM on a
// rollout; clients that reconnect resync from their last seq, so nothing is
// lost while they move.
func (h *Hub) Drain() {
	if !h.draining.CompareAndSwap(false, true) {
		return
	}

	h.mu.RLock()
	var all []*Conn
	for _, conns := range h.users {
		for c := range conns {
			all = append(all, c)
		}
	}
	h.mu.RUnlock()

	window := h.cfg.DrainWindow
	slog.Info("draining gateway node", "node", h.cfg.NodeID, "connections", len(all), "window", window)
	for i, c := range all {
		delay := time.Duration(int64(window) * int64(i) / int64(max(len(all), 1)))
		retry := time.Duration(rand.Int64N(int64(window)))
		time.AfterFunc(delay, func() { c.reconnect(retry) })
	}

	time.AfterFunc(window, func() {
		if h.rdb != nil {
			_ = h.rdb.Del(context.Background(), aliveKey(h.cfg.NodeID)).Err()
		}
	})
}

func (h *Hub) drainOnSignal() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, os.Interrupt)
	<-signals
	h.Drain()
}

// Members returns a conversation's active member ids, cached for a few
// seconds; typing and receipt frames use it, so a burst of them doesn't hit
// the database each time.
func (h *Hub) Members(ctx context.Context, conversationID int64) ([]int64, error) {
	return h.members.get(ctx, conversationID)
}

type memberEntry struct {
	ids []int64
	at  time.Time
}

type memberCache struct {
	mu      sync.Mutex
	entries map[int64]memberEntry
}

const memberCacheTTL = 5 * time.Second

func (m *memberCache) get(ctx context.Context, conversationID int64) ([]int64, error) {
	m.mu.Lock()
	entry, ok := m.entries[conversationID]
	m.mu.Unlock()
	if ok && time.Since(entry.at) < memberCacheTTL {
		return entry.ids, nil
	}

	ids, err := chat.ActiveMemberIDs(ctx, conversationID)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	if len(m.entries) > 100_000 {
		clear(m.entries)
	}
	m.entries[conversationID] = memberEntry{ids: ids, at: time.Now()}
	m.mu.Unlock()

	return ids, nil
}

func frameType(raw []byte) string {
	var head struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(raw, &head)

	return head.Type
}

func chunks[T any](items []T, size int) func(func([]T) bool) {
	return func(yield func([]T) bool) {
		for start := 0; start < len(items); start += size {
			if !yield(items[start:min(start+size, len(items))]) {
				return
			}
		}
	}
}
