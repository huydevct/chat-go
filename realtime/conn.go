package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/time/rate"

	"app/chat"
	"app/metrics"
)

// Conn is one client connection. Three goroutines share it: the read loop
// (Serve's own, handling frames in order), the write loop (the only writer
// to the socket), and the receipt flusher.
type Conn struct {
	hub    *Hub
	id     string
	userID int64
	ws     *websocket.Conn

	out       chan outbound
	closed    chan struct{}
	closeOnce sync.Once

	limiter *rate.Limiter

	mu        sync.Mutex
	delivered map[int64]int64
	read      map[int64]int64
}

type outbound struct {
	data      []byte
	kind      string
	createdAt int64
}

// Serve upgrades the request to a WebSocket and runs the connection until
// it closes. The user is already authenticated by the caller. r's context
// carries the Laravel application, so database and Valkey calls work in it.
func (h *Hub) Serve(w http.ResponseWriter, r *http.Request, userID int64) {
	ctx := r.Context()
	if h.draining.Load() {
		http.Error(w, "node is draining, reconnect", http.StatusServiceUnavailable)
		return
	}
	if err := h.Start(ctx); err != nil {
		slog.ErrorContext(ctx, "gateway unavailable", "err", err)
		http.Error(w, "gateway unavailable", http.StatusServiceUnavailable)
		return
	}

	options := &websocket.AcceptOptions{OriginPatterns: h.cfg.OriginPatterns}
	if h.cfg.Compression {
		options.CompressionMode = websocket.CompressionContextTakeover
	}
	ws, err := websocket.Accept(w, r, options)
	if err != nil {
		return
	}
	ws.SetReadLimit(64 << 10)

	c := &Conn{
		hub:       h,
		id:        newConnID(),
		userID:    userID,
		ws:        ws,
		out:       make(chan outbound, h.cfg.SendBuffer),
		closed:    make(chan struct{}),
		limiter:   rate.NewLimiter(rate.Limit(h.cfg.SendRate), h.cfg.SendBurst),
		delivered: map[int64]int64{},
		read:      map[int64]int64{},
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if err := h.register(ctx, c); err != nil {
		slog.ErrorContext(ctx, "register connection", "err", err)
		ws.Close(websocket.StatusInternalError, "registry unavailable")
		return
	}
	defer h.unregister(context.WithoutCancel(ctx), c)

	go c.writeLoop(ctx, cancel)
	go c.flushLoop(ctx)

	c.enqueue(outbound{data: encode(Frame{Type: TypeHello, Node: h.cfg.NodeID, ConnID: c.id, UserID: userID}), kind: TypeHello})

	reason := c.readLoop(ctx)
	c.close(websocket.StatusNormalClosure, "")
	c.flushReceipts(context.WithoutCancel(ctx))
	metrics.Disconnects.WithLabelValues(reason).Inc()
}

func (c *Conn) readLoop(ctx context.Context) string {
	for {
		kind, data, err := c.ws.Read(ctx)
		if err != nil {
			return closeReason(err)
		}
		if kind != websocket.MessageText {
			c.sendError("", 0, "bad_frame", "frames must be JSON text")
			continue
		}

		var frame Frame
		if err := json.Unmarshal(data, &frame); err != nil {
			c.sendError("", 0, "bad_frame", "frame is not valid JSON")
			continue
		}
		metrics.FramesIn.WithLabelValues(knownType(frame.Type)).Inc()
		c.handle(ctx, frame)
	}
}

func (c *Conn) handle(ctx context.Context, f Frame) {
	switch f.Type {
	case TypePing:
		c.enqueue(outbound{data: encode(Frame{Type: TypePong, ID: f.ID}), kind: TypePong})
	case TypeSend:
		c.send(ctx, f)
	case TypeAck:
		c.recordReceipt(c.delivered, f.ConversationID, f.Seq)
	case TypeRead:
		c.recordReceipt(c.read, f.ConversationID, f.Seq)
	case TypeSync:
		c.sync(ctx, f)
	case TypeTyping:
		c.typing(ctx, f)
	default:
		c.sendError(f.ClientMsgID, f.ConversationID, "unknown_type", "unknown frame type "+strconv.Quote(f.Type))
	}
}

// send persists the message and answers with a server ack ("sent"). The ack
// goes out only after the commit, so a client that got "sent" never needs to
// resend; one that didn't resends with the same client_msg_id and gets the
// original back (Duplicate).
func (c *Conn) send(ctx context.Context, f Frame) {
	if !c.limiter.Allow() {
		metrics.SendErrors.WithLabelValues("rate_limited").Inc()
		c.sendError(f.ClientMsgID, f.ConversationID, "rate_limited", "Slow down.")
		return
	}

	started := time.Now()
	sent, err := chat.SendMessage(ctx, chat.Send{
		ConversationID: f.ConversationID,
		SenderID:       c.userID,
		ClientMsgID:    f.ClientMsgID,
		Body:           f.Body,
	})
	if err != nil {
		code, message := describe(err)
		if code == "internal" {
			slog.ErrorContext(ctx, "send message", "err", err, "user", c.userID, "conversation", f.ConversationID)
		}
		metrics.SendErrors.WithLabelValues(code).Inc()
		c.sendError(f.ClientMsgID, f.ConversationID, code, message)
		return
	}
	metrics.SendDuration.Observe(time.Since(started).Seconds())
	if sent.Duplicate {
		metrics.MessagesDuplicate.Inc()
	} else {
		metrics.MessagesStored.Inc()
	}

	message := sent.Message
	c.enqueue(outbound{kind: TypeSent, data: encode(Frame{
		Type:           TypeSent,
		ConversationID: message.ConversationID,
		ClientMsgID:    f.ClientMsgID,
		Seq:            message.Seq,
		Message:        &message,
		Duplicate:      sent.Duplicate,
	})})
}

// sync streams what the client missed. It waits for room in the send buffer
// rather than dropping the client, since the client asked for this volume.
func (c *Conn) sync(ctx context.Context, f Frame) {
	cursors := map[int64]int64{}
	for key, seq := range f.Cursors {
		id, err := strconv.ParseInt(key, 10, 64)
		if err == nil {
			cursors[id] = seq
		}
	}

	deltas, err := chat.Sync(ctx, c.userID, cursors, f.Limit)
	if err != nil {
		slog.ErrorContext(ctx, "sync", "err", err, "user", c.userID)
		c.sendError("", 0, "internal", "Sync failed, retry.")
		return
	}

	for i := range deltas {
		if !c.enqueueWait(ctx, outbound{kind: TypeSyncBatch, data: encode(Frame{Type: TypeSyncBatch, ID: f.ID, Delta: &deltas[i]})}) {
			return
		}
	}
	c.enqueueWait(ctx, outbound{kind: TypeSyncDone, data: encode(Frame{Type: TypeSyncDone, ID: f.ID})})
}

// typing is best-effort and never stored: it goes straight to the other
// members' nodes, skipping the outbox and Kafka.
func (c *Conn) typing(ctx context.Context, f Frame) {
	if !c.limiter.Allow() {
		return
	}
	members, err := c.hub.Members(ctx, f.ConversationID)
	if err != nil || !contains(members, c.userID) {
		return
	}
	others := without(members, c.userID)
	if len(others) > c.hub.cfg.ReceiptFanoutLimit {
		return
	}
	_, _ = Publish(ctx, c.hub.rdb, others, Frame{Type: TypeTyping, ConversationID: f.ConversationID, UserID: c.userID}, time.Time{})
}

func (c *Conn) recordReceipt(marks map[int64]int64, conversationID, seq int64) {
	if conversationID <= 0 || seq <= 0 {
		return
	}
	c.mu.Lock()
	marks[conversationID] = max(marks[conversationID], seq)
	c.mu.Unlock()
}

// flushLoop writes the receipts collected since the last flush. Acks arrive
// once per message; batching them turns a burst of N acks into one UPDATE
// per conversation (ADR-6).
func (c *Conn) flushLoop(ctx context.Context) {
	ticker := time.NewTicker(c.hub.cfg.ReceiptFlush)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.flushReceipts(ctx)
		}
	}
}

func (c *Conn) flushReceipts(ctx context.Context) {
	c.mu.Lock()
	delivered, read := c.delivered, c.read
	c.delivered, c.read = map[int64]int64{}, map[int64]int64{}
	c.mu.Unlock()

	for id, seq := range read {
		c.applyReceipt(ctx, chat.MarkRead, id, seq)
		delete(delivered, id)
	}
	for id, seq := range delivered {
		c.applyReceipt(ctx, chat.MarkDelivered, id, seq)
	}
}

func (c *Conn) applyReceipt(ctx context.Context, mark func(context.Context, int64, int64, int64) (chat.Watermark, bool, error), conversationID, seq int64) {
	watermark, changed, err := mark(ctx, c.userID, conversationID, seq)
	if err != nil {
		var domain *chat.Error
		if !errors.As(err, &domain) {
			slog.WarnContext(ctx, "receipt", "err", err)
		}
		return
	}
	if !changed {
		return
	}

	members, err := c.hub.Members(ctx, conversationID)
	if err != nil || len(members) > c.hub.cfg.ReceiptFanoutLimit {
		return
	}
	_, _ = Publish(ctx, c.hub.rdb, members, Frame{Type: TypeReceipt, ConversationID: conversationID, Receipt: &watermark}, time.Time{})
}

func (c *Conn) writeLoop(ctx context.Context, cancel context.CancelFunc) {
	defer cancel()
	ping := time.NewTicker(c.hub.cfg.PingInterval)
	defer ping.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-c.closed:
			return
		case m := <-c.out:
			writeCtx, done := context.WithTimeout(ctx, c.hub.cfg.WriteTimeout)
			err := c.ws.Write(writeCtx, websocket.MessageText, m.data)
			done()
			if err != nil {
				c.close(websocket.StatusGoingAway, "write failed")
				return
			}
			metrics.Delivered.WithLabelValues(knownType(m.kind)).Inc()
			if m.createdAt > 0 {
				metrics.DeliveryLatency.Observe(time.Since(time.UnixMicro(m.createdAt)).Seconds())
			}
		case <-ping.C:
			pingCtx, done := context.WithTimeout(ctx, c.hub.cfg.WriteTimeout)
			err := c.ws.Ping(pingCtx)
			done()
			if err != nil {
				c.close(websocket.StatusGoingAway, "ping timeout")
				return
			}
		}
	}
}

// enqueue never blocks: the Valkey listener calls it for every connection on
// the node, and one stuck client must not hold up the rest. A client whose
// buffer is full is disconnected; it will reconnect and sync (ADR-8).
func (c *Conn) enqueue(m outbound) {
	select {
	case <-c.closed:
	case c.out <- m:
	default:
		metrics.Disconnects.WithLabelValues("slow_consumer").Inc()
		c.close(websocket.StatusTryAgainLater, "slow consumer, reconnect and sync")
	}
}

func (c *Conn) enqueueWait(ctx context.Context, m outbound) bool {
	select {
	case c.out <- m:
		return true
	case <-c.closed:
	case <-ctx.Done():
	}

	return false
}

func (c *Conn) sendError(clientMsgID string, conversationID int64, code, message string) {
	c.enqueue(outbound{kind: TypeError, data: encode(Frame{
		Type: TypeError, ClientMsgID: clientMsgID, ConversationID: conversationID, Code: code, Error: message,
	})})
}

func (c *Conn) reconnect(after time.Duration) {
	select {
	case c.out <- outbound{kind: TypeReconnect, data: encode(Frame{Type: TypeReconnect, RetryAfterMs: after.Milliseconds()})}:
	default:
	}
	time.AfterFunc(200*time.Millisecond, func() { c.close(websocket.StatusServiceRestart, "node draining") })
}

// close never blocks the caller: the close handshake waits on the peer.
func (c *Conn) close(code websocket.StatusCode, reason string) {
	c.closeOnce.Do(func() {
		close(c.closed)
		go c.ws.Close(code, reason)
	})
}

func describe(err error) (code, message string) {
	var domain *chat.Error
	if errors.As(err, &domain) {
		return domain.Code, domain.Message
	}

	return "internal", "Something went wrong, retry with the same client_msg_id."
}

func closeReason(err error) string {
	switch websocket.CloseStatus(err) {
	case websocket.StatusNormalClosure, websocket.StatusGoingAway:
		return "client_closed"
	case -1:
		if errors.Is(err, context.Canceled) {
			return "server_closed"
		}

		return "network"
	default:
		return "protocol"
	}
}

var frameTypes = map[string]bool{
	TypeSend: true, TypeAck: true, TypeRead: true, TypeSync: true, TypeTyping: true, TypePing: true,
	TypeHello: true, TypeSent: true, TypeMessage: true, TypeNewMessages: true, TypeSyncBatch: true,
	TypeSyncDone: true, TypeReceipt: true, TypePong: true, TypeError: true, TypeReconnect: true,
}

// knownType keeps metric label cardinality bounded.
func knownType(t string) string {
	if frameTypes[t] {
		return t
	}

	return "other"
}

func contains(ids []int64, id int64) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}

	return false
}

func without(ids []int64, id int64) []int64 {
	out := make([]int64, 0, len(ids))
	for _, v := range ids {
		if v != id {
			out = append(out, v)
		}
	}

	return out
}
