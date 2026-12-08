package chatclient

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	"github.com/coder/websocket"

	"app/models"
	"app/realtime"
)

type EventKind string

const (
	// Delivered is a message appended to the local log, in seq order, once.
	Delivered    EventKind = "delivered"
	Connected    EventKind = "connected"
	Disconnected EventKind = "disconnected"
	Receipt      EventKind = "receipt"
	Typing       EventKind = "typing"
	ServerError  EventKind = "error"
)

type Event struct {
	Kind    EventKind
	Message *models.Message
	Frame   realtime.Frame
	Node    string
	Err     error
}

type Options struct {
	// Cursors are the last seq already held per conversation. Missing
	// conversations start at 0, so a fresh session syncs all history.
	Cursors map[int64]int64
	// EventBuffer sizes the Events channel; the session blocks when full.
	EventBuffer int
	MinBackoff  time.Duration
	MaxBackoff  time.Duration
	// AutoAck sends a delivery ack for every message appended (default on).
	DisableAutoAck bool
}

// Session is a self-healing WebSocket session. Everything that touches the
// per-conversation state runs on its read goroutine, in frame order.
type Session struct {
	client *Client
	opts   Options
	events chan Event

	writeMu sync.Mutex
	ws      *websocket.Conn

	mu      sync.Mutex
	last    map[int64]int64
	pending map[string]*pending

	syncing    bool
	syncAgain  bool
	connected  chan struct{}
	connOnce   sync.Once
	cancel     context.CancelFunc
	done       chan struct{}
	node       atomic.Value
	Reconnects atomic.Int64
	Duplicates atomic.Int64
	Gaps       atomic.Int64
}

type pending struct {
	frame realtime.Frame
	done  chan sendResult
}

type sendResult struct {
	message models.Message
	err     error
}

// SendError is a send the server refused for good (not retryable).
type SendError struct{ Code, Message string }

func (e *SendError) Error() string { return e.Code + ": " + e.Message }

func (c *Client) Open(ctx context.Context, opts Options) *Session {
	if opts.EventBuffer <= 0 {
		opts.EventBuffer = 4096
	}
	if opts.MinBackoff <= 0 {
		opts.MinBackoff = 100 * time.Millisecond
	}
	if opts.MaxBackoff <= 0 {
		opts.MaxBackoff = 5 * time.Second
	}

	ctx, cancel := context.WithCancel(ctx)
	s := &Session{
		client:    c,
		opts:      opts,
		events:    make(chan Event, opts.EventBuffer),
		last:      map[int64]int64{},
		pending:   map[string]*pending{},
		connected: make(chan struct{}),
		cancel:    cancel,
		done:      make(chan struct{}),
	}
	for id, seq := range opts.Cursors {
		s.last[id] = seq
	}
	go s.run(ctx)

	return s
}

func (s *Session) Events() <-chan Event { return s.events }

// WaitConnected blocks until the first connection is up.
func (s *Session) WaitConnected(ctx context.Context) error {
	select {
	case <-s.connected:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Session) Node() string {
	node, _ := s.node.Load().(string)
	return node
}

func (s *Session) LastSeq(conversationID int64) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.last[conversationID]
}

func (s *Session) Close() {
	s.cancel()
	<-s.done
}

// Send sends a message and waits for the server ack. It survives
// reconnects: until acknowledged, the send is replayed on every new
// connection with the same client_msg_id, and the server stores it once.
func (s *Session) Send(ctx context.Context, conversationID int64, body string) (models.Message, error) {
	return s.SendWithID(ctx, conversationID, uuid.NewV7().String(), body)
}

func (s *Session) SendWithID(ctx context.Context, conversationID int64, clientMsgID, body string) (models.Message, error) {
	p := &pending{
		frame: realtime.Frame{Type: realtime.TypeSend, ConversationID: conversationID, ClientMsgID: clientMsgID, Body: body},
		done:  make(chan sendResult, 1),
	}
	s.mu.Lock()
	s.pending[clientMsgID] = p
	s.mu.Unlock()

	_ = s.write(ctx, p.frame)

	select {
	case r := <-p.done:
		return r.message, r.err
	case <-ctx.Done():
		s.mu.Lock()
		delete(s.pending, clientMsgID)
		s.mu.Unlock()
		return models.Message{}, ctx.Err()
	}
}

func (s *Session) Read(ctx context.Context, conversationID, seq int64) error {
	return s.write(ctx, realtime.Frame{Type: realtime.TypeRead, ConversationID: conversationID, Seq: seq})
}

func (s *Session) Typing(ctx context.Context, conversationID int64) error {
	return s.write(ctx, realtime.Frame{Type: realtime.TypeTyping, ConversationID: conversationID})
}

var errNotConnected = errors.New("chatclient: not connected")

func (s *Session) write(ctx context.Context, f realtime.Frame) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.ws == nil {
		return errNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	return s.ws.Write(ctx, websocket.MessageText, data)
}

func (s *Session) run(ctx context.Context) {
	defer close(s.done)
	defer close(s.events)

	attempt := 0
	for ctx.Err() == nil {
		ws, err := s.dial(ctx, attempt)
		if err != nil {
			attempt++
			sleep(ctx, backoff(attempt, s.opts.MinBackoff, s.opts.MaxBackoff))
			continue
		}

		retryAfter := s.serve(ctx, ws)
		attempt++
		s.Reconnects.Add(1)
		s.emit(ctx, Event{Kind: Disconnected})
		if retryAfter > 0 {
			sleep(ctx, retryAfter)
			attempt = 0
		} else {
			sleep(ctx, backoff(attempt, s.opts.MinBackoff, s.opts.MaxBackoff))
		}
	}
}

func (s *Session) dial(ctx context.Context, attempt int) (*websocket.Conn, error) {
	endpoints := append([]string{s.client.BaseURL}, s.client.Endpoints...)
	base := strings.TrimRight(endpoints[attempt%len(endpoints)], "/")
	url := strings.Replace(base, "http", "ws", 1) + "/ws?token=" + s.client.Token
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	ws, res, err := websocket.Dial(dialCtx, url, &websocket.DialOptions{HTTPClient: &http.Client{Timeout: 10 * time.Second}})
	if res != nil && res.Body != nil {
		res.Body.Close()
	}
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(16 << 20)

	return ws, nil
}

// serve runs one connection: resync, replay unacked sends, then read frames
// until the connection ends. It returns how long the server asked to wait
// before reconnecting (on a drain), or 0.
func (s *Session) serve(ctx context.Context, ws *websocket.Conn) time.Duration {
	s.writeMu.Lock()
	s.ws = ws
	s.writeMu.Unlock()
	defer func() {
		s.writeMu.Lock()
		s.ws = nil
		s.writeMu.Unlock()
		ws.CloseNow()
	}()

	s.mu.Lock()
	s.syncing, s.syncAgain = false, false
	s.mu.Unlock()

	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			return 0
		}
		var f realtime.Frame
		if err := json.Unmarshal(data, &f); err != nil {
			continue
		}
		if retry, stop := s.handle(ctx, f); stop {
			return max(retry, time.Millisecond)
		}
	}
}

func (s *Session) handle(ctx context.Context, f realtime.Frame) (time.Duration, bool) {
	switch f.Type {
	case realtime.TypeHello:
		s.node.Store(f.Node)
		s.startSync(ctx)
		s.replayPending(ctx)
		s.connOnce.Do(func() { close(s.connected) })
		s.emit(ctx, Event{Kind: Connected, Node: f.Node, Frame: f})

	case realtime.TypeSent:
		s.mu.Lock()
		p := s.pending[f.ClientMsgID]
		delete(s.pending, f.ClientMsgID)
		s.mu.Unlock()
		if f.Message != nil {
			s.append(ctx, *f.Message, false)
			if p != nil {
				p.done <- sendResult{message: *f.Message}
			}
		}

	case realtime.TypeMessage:
		if f.Message != nil {
			s.append(ctx, *f.Message, false)
		}

	case realtime.TypeNewMessages:
		if f.Seq > s.LastSeq(f.ConversationID) {
			s.startSync(ctx)
		}

	case realtime.TypeSyncBatch:
		if f.Delta != nil {
			for _, m := range f.Delta.Messages {
				s.append(ctx, m, true)
			}
			if f.Delta.HasMore {
				s.mu.Lock()
				s.syncAgain = true
				s.mu.Unlock()
			}
		}

	case realtime.TypeSyncDone:
		s.mu.Lock()
		again := s.syncAgain
		s.syncing, s.syncAgain = false, false
		s.mu.Unlock()
		if again {
			s.startSync(ctx)
		}

	case realtime.TypeError:
		s.failPending(ctx, f)
		s.emit(ctx, Event{Kind: ServerError, Frame: f})

	case realtime.TypeReceipt:
		s.emit(ctx, Event{Kind: Receipt, Frame: f})

	case realtime.TypeTyping:
		s.emit(ctx, Event{Kind: Typing, Frame: f})

	case realtime.TypeReconnect:
		return time.Duration(f.RetryAfterMs) * time.Millisecond, true
	}

	return 0, false
}

// append is the ordering rule: a message is appended only if it is the next
// seq. An older seq is a duplicate (at-least-once delivery) and is dropped;
// a newer one means something was missed, so the session resyncs instead of
// showing it out of order. Sync batches are contiguous from the cursor (or
// from when the user joined), so their first message may skip ahead.
func (s *Session) append(ctx context.Context, m models.Message, fromSync bool) {
	s.mu.Lock()
	last := s.last[m.ConversationID]
	switch {
	case m.Seq <= last:
		s.mu.Unlock()
		s.Duplicates.Add(1)
		return
	case m.Seq > last+1 && !fromSync:
		s.mu.Unlock()
		s.Gaps.Add(1)
		s.startSync(ctx)
		return
	}
	s.last[m.ConversationID] = m.Seq
	s.mu.Unlock()

	s.emit(ctx, Event{Kind: Delivered, Message: &m})
	if !s.opts.DisableAutoAck {
		_ = s.write(ctx, realtime.Frame{Type: realtime.TypeAck, ConversationID: m.ConversationID, Seq: m.Seq})
	}
}

// startSync asks for everything after the local cursors. One sync runs at a
// time; asks that arrive meanwhile fold into one more round.
func (s *Session) startSync(ctx context.Context) {
	s.mu.Lock()
	if s.syncing {
		s.syncAgain = true
		s.mu.Unlock()
		return
	}
	s.syncing = true
	cursors := make(map[string]int64, len(s.last))
	for id, seq := range s.last {
		cursors[strconv.FormatInt(id, 10)] = seq
	}
	s.mu.Unlock()

	if err := s.write(ctx, realtime.Frame{Type: realtime.TypeSync, Cursors: cursors}); err != nil {
		s.mu.Lock()
		s.syncing = false
		s.mu.Unlock()
	}
}

func (s *Session) replayPending(ctx context.Context) {
	s.mu.Lock()
	frames := make([]realtime.Frame, 0, len(s.pending))
	for _, p := range s.pending {
		frames = append(frames, p.frame)
	}
	s.mu.Unlock()

	for _, f := range frames {
		_ = s.write(ctx, f)
	}
}

var retryable = map[string]bool{"internal": true, "rate_limited": true}

func (s *Session) failPending(ctx context.Context, f realtime.Frame) {
	if f.ClientMsgID == "" {
		return
	}
	s.mu.Lock()
	p := s.pending[f.ClientMsgID]
	if p != nil && !retryable[f.Code] {
		delete(s.pending, f.ClientMsgID)
	}
	s.mu.Unlock()
	if p == nil {
		return
	}

	if retryable[f.Code] {
		time.AfterFunc(backoff(1, 200*time.Millisecond, time.Second), func() { _ = s.write(ctx, p.frame) })
		return
	}
	p.done <- sendResult{err: &SendError{Code: f.Code, Message: f.Error}}
}

func (s *Session) emit(ctx context.Context, e Event) {
	select {
	case s.events <- e:
	case <-ctx.Done():
	}
}

// backoff is exponential with full jitter, so clients dropped together
// (a gateway dying) don't come back in lockstep.
func backoff(attempt int, base, ceiling time.Duration) time.Duration {
	d := base << min(attempt, 16)
	if d <= 0 || d > ceiling {
		d = ceiling
	}

	return time.Duration(rand.Int64N(int64(d)) + 1)
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
