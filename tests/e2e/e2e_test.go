//go:build e2e

// End-to-end tests against a running stack: two gateway nodes, outbox:relay,
// fanout:work and queue:work (see `make e2e`). They check the roadmap's
// delivery claims through the real client: across nodes, in order, once.
package e2e_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"app/chatclient"
	"app/models"
)

func nodes(t *testing.T) []string {
	raw := os.Getenv("CHAT_E2E_NODES")
	if raw == "" {
		raw = "http://127.0.0.1:8100,http://127.0.0.1:8101"
	}
	list := strings.Split(raw, ",")
	if len(list) < 2 {
		t.Fatal("CHAT_E2E_NODES needs two gateway URLs")
	}

	return list
}

func newUser(t *testing.T, ctx context.Context, base, name string) *chatclient.Client {
	t.Helper()
	c := chatclient.New(base)
	email := fmt.Sprintf("%s-%d@e2e.test", name, rand.Int64())
	if err := c.Register(ctx, name, email, "password123"); err != nil {
		t.Fatalf("register %s: %v", name, err)
	}

	return c
}

// collect drains a session's delivered messages for one conversation until
// it has want of them or the deadline passes.
func collect(t *testing.T, s *chatclient.Session, conversationID int64, want int, timeout time.Duration) []models.Message {
	t.Helper()
	var got []models.Message
	deadline := time.After(timeout)
	for len(got) < want {
		select {
		case e, ok := <-s.Events():
			if !ok {
				t.Fatalf("session closed after %d/%d messages", len(got), want)
			}
			if e.Kind == chatclient.Delivered && e.Message.ConversationID == conversationID {
				got = append(got, *e.Message)
			}
		case <-deadline:
			t.Fatalf("timed out with %d/%d messages", len(got), want)
		}
	}

	return got
}

func assertDense(t *testing.T, messages []models.Message, from int64) {
	t.Helper()
	for i, m := range messages {
		if m.Seq != from+int64(i) {
			t.Fatalf("message %d has seq %d, want %d (order or gap broken)", i, m.Seq, from+int64(i))
		}
	}
}

func TestMessagesCrossGatewayNodesInOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	urls := nodes(t)
	ada := newUser(t, ctx, urls[0], "ada")
	bob := newUser(t, ctx, urls[1], "bob")
	conv, err := ada.Direct(ctx, bob.User.ID)
	if err != nil {
		t.Fatal(err)
	}

	adaSession := ada.Open(ctx, chatclient.Options{})
	defer adaSession.Close()
	bobSession := bob.Open(ctx, chatclient.Options{})
	defer bobSession.Close()
	_ = adaSession.WaitConnected(ctx)
	_ = bobSession.WaitConnected(ctx)
	if adaSession.Node() == bobSession.Node() {
		t.Fatalf("both sessions on node %s; want different nodes", adaSession.Node())
	}
	go drain(adaSession)

	const count = 200
	started := time.Now()
	for i := range count {
		if _, err := adaSession.Send(ctx, conv.ID, fmt.Sprintf("hello %d", i)); err != nil {
			t.Fatal(err)
		}
	}

	got := collect(t, bobSession, conv.ID, count, 30*time.Second)
	assertDense(t, got, 1)
	for i, m := range got {
		if m.Body != fmt.Sprintf("hello %d", i) {
			t.Fatalf("message %d body %q", i, m.Body)
		}
	}
	t.Logf("%d messages ada@%s → bob@%s in %v", count, adaSession.Node(), bobSession.Node(), time.Since(started))
}

func TestReplayedClientMsgIDIsStoredOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	urls := nodes(t)
	ada := newUser(t, ctx, urls[0], "ada")
	bob := newUser(t, ctx, urls[1], "bob")
	conv, err := ada.Direct(ctx, bob.User.ID)
	if err != nil {
		t.Fatal(err)
	}

	id := uuid.NewV7().String()
	var seqs []int64
	var dups []bool
	for range 3 {
		m, dup, err := ada.SendHTTP(ctx, conv.ID, id, "only once")
		if err != nil {
			t.Fatal(err)
		}
		seqs, dups = append(seqs, m.Seq), append(dups, dup)
	}
	if seqs[0] != seqs[1] || seqs[1] != seqs[2] || !slices.Equal(dups, []bool{false, true, true}) {
		t.Fatalf("seqs %v duplicates %v; want one stored message", seqs, dups)
	}

	page, err := bob.MessagesAfter(ctx, conv.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) != 1 {
		t.Fatalf("stored %d messages, want 1", len(page.Messages))
	}
}

func TestConcurrentSendersGetDenseSequence(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	urls := nodes(t)

	const members, perMember = 5, 40
	users := make([]*chatclient.Client, members)
	for i := range users {
		users[i] = newUser(t, ctx, urls[i%len(urls)], fmt.Sprintf("u%d", i))
	}
	var ids []int64
	for _, u := range users[1:] {
		ids = append(ids, u.User.ID)
	}
	conv, err := users[0].Group(ctx, "race", ids)
	if err != nil {
		t.Fatal(err)
	}

	sessions := make([]*chatclient.Session, members)
	for i, u := range users {
		sessions[i] = u.Open(ctx, chatclient.Options{Cursors: map[int64]int64{conv.ID: conv.LastSeq}})
		defer sessions[i].Close()
		_ = sessions[i].WaitConnected(ctx)
	}

	results := make([][]models.Message, members)
	var readers sync.WaitGroup
	for i := range sessions {
		readers.Go(func() { results[i] = collect(t, sessions[i], conv.ID, members*perMember, 45*time.Second) })
	}

	var senders sync.WaitGroup
	for i := range sessions {
		senders.Go(func() {
			for j := range perMember {
				if _, err := sessions[i].Send(ctx, conv.ID, fmt.Sprintf("%d-%d", i, j)); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	senders.Wait()
	readers.Wait()

	for i, got := range results {
		assertDense(t, got, conv.LastSeq+1)
		if i > 0 && !slices.EqualFunc(got, results[0], func(a, b models.Message) bool { return a.Body == b.Body }) {
			t.Fatalf("member %d saw a different order than member 0", i)
		}
	}
}

func TestReconnectingClientSyncsWhatItMissed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	urls := nodes(t)
	ada := newUser(t, ctx, urls[0], "ada")
	bob := newUser(t, ctx, urls[1], "bob")
	conv, err := ada.Direct(ctx, bob.User.ID)
	if err != nil {
		t.Fatal(err)
	}

	send := func(n int, prefix string) {
		for i := range n {
			if _, _, err := ada.SendHTTP(ctx, conv.ID, uuid.NewV7().String(), fmt.Sprintf("%s %d", prefix, i)); err != nil {
				t.Fatal(err)
			}
		}
	}

	send(20, "while offline")
	first := bob.Open(ctx, chatclient.Options{})
	got := collect(t, first, conv.ID, 20, 15*time.Second)
	assertDense(t, got, 1)
	cursor := first.LastSeq(conv.ID)
	first.Close()

	send(10, "while away again")
	second := bob.Open(ctx, chatclient.Options{Cursors: map[int64]int64{conv.ID: cursor}})
	defer second.Close()
	got = collect(t, second, conv.ID, 10, 15*time.Second)
	assertDense(t, got, cursor+1)
	if got[0].Body != "while away again 0" {
		t.Fatalf("first synced message %q", got[0].Body)
	}
}

func TestOfflineMemberGetsOneCoalescedNotification(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for PUSH_DELAY")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	urls := nodes(t)
	ada := newUser(t, ctx, urls[0], "ada")
	bob := newUser(t, ctx, urls[1], "bob")
	conv, err := ada.Direct(ctx, bob.User.ID)
	if err != nil {
		t.Fatal(err)
	}

	for i := range 3 {
		if _, _, err := ada.SendHTTP(ctx, conv.ID, uuid.NewV7().String(), fmt.Sprintf("ping %d", i)); err != nil {
			t.Fatal(err)
		}
	}

	type notification struct {
		ConversationID int64  `json:"conversation_id"`
		UnreadCount    int    `json:"unread_count"`
		Body           string `json:"body"`
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var out struct {
			Notifications []notification `json:"notifications"`
		}
		if err := bob.Get(ctx, "/api/notifications", &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Notifications) > 0 {
			if len(out.Notifications) != 1 || out.Notifications[0].UnreadCount != 3 {
				t.Fatalf("notifications %+v; want one for 3 messages", out.Notifications)
			}
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatal("no notification arrived")
}

func drain(s *chatclient.Session) {
	for range s.Events() {
	}
}
