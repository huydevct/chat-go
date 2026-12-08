package chatclient

import (
	"context"
	"math/rand/v2"
	"testing"
	"testing/quick"

	"app/chat"
	"app/models"
	"app/realtime"
)

func newTestSession() *Session {
	return &Session{
		opts:      Options{DisableAutoAck: true},
		events:    make(chan Event, 100_000),
		last:      map[int64]int64{},
		pending:   map[string]*pending{},
		connected: make(chan struct{}),
	}
}

func message(seq int64) *models.Message {
	return &models.Message{ConversationID: 1, Seq: seq}
}

// TestDeliveryIsInOrderAndExactlyOnce is the client half of the roadmap's
// ordering claim, as a property: whatever subset, order and number of copies
// of the live "message" frames arrive (at-least-once delivery, lost pub/sub
// frames, races between nodes), and however a resync's answer is split into
// pages, the session appends 1..n exactly once and in order.
func TestDeliveryIsInOrderAndExactlyOnce(t *testing.T) {
	property := func(seed uint64, size uint8) bool {
		n := int64(size%200) + 1
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		s := newTestSession()
		ctx := context.Background()

		var live []int64
		for seq := int64(1); seq <= n; seq++ {
			for range rng.IntN(3) {
				live = append(live, seq)
			}
		}
		rng.Shuffle(len(live), func(i, j int) { live[i], live[j] = live[j], live[i] })
		for _, seq := range live {
			s.handle(ctx, realtime.Frame{Type: realtime.TypeMessage, Message: message(seq)})
		}

		// The server answers a sync with everything after the cursor, in pages.
		for s.LastSeq(1) < n {
			from := s.LastSeq(1)
			to := min(n, from+int64(rng.IntN(20)+1))
			var page []models.Message
			for seq := from + 1; seq <= to; seq++ {
				page = append(page, *message(seq))
			}
			s.handle(ctx, realtime.Frame{Type: realtime.TypeSyncBatch, Delta: &chat.Delta{ConversationID: 1, Messages: page, HasMore: to < n}})
			s.handle(ctx, realtime.Frame{Type: realtime.TypeSyncDone})
			if dup := rng.IntN(int(n)) + 1; dup <= int(to) {
				s.handle(ctx, realtime.Frame{Type: realtime.TypeMessage, Message: message(int64(dup))})
			}
		}

		close(s.events)
		want := int64(1)
		for e := range s.events {
			if e.Kind != Delivered {
				continue
			}
			if e.Message.Seq != want {
				return false
			}
			want++
		}

		return want == n+1
	}

	if err := quick.Check(property, &quick.Config{MaxCount: 500}); err != nil {
		t.Fatal(err)
	}
}

func TestAGapTriggersAResyncInsteadOfShowingTheMessage(t *testing.T) {
	s := newTestSession()
	ctx := context.Background()

	s.handle(ctx, realtime.Frame{Type: realtime.TypeMessage, Message: message(1)})
	s.handle(ctx, realtime.Frame{Type: realtime.TypeMessage, Message: message(3)})

	if s.LastSeq(1) != 1 || s.Gaps.Load() != 1 {
		t.Fatalf("last=%d gaps=%d; want 1 and 1", s.LastSeq(1), s.Gaps.Load())
	}
}

func TestBackoffStaysWithinItsCeiling(t *testing.T) {
	for attempt := range 40 {
		if d := backoff(attempt, 100, 5000); d <= 0 || d > 5000 {
			t.Fatalf("attempt %d: backoff %v out of range", attempt, d)
		}
	}
}
