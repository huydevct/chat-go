package main

import (
	"context"
	"fmt"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"app/chatclient"
)

func connections(ctx context.Context, cfg config) error {
	rssBefore := sumGauge(cfg.metrics, "process_resident_memory_bytes")
	goroutinesBefore := sumGauge(cfg.metrics, "go_goroutines")

	clients, err := register(ctx, cfg)
	if err != nil {
		return err
	}
	sessions, err := open(ctx, cfg, clients, nil)
	defer closeAll(sessions)
	if err != nil {
		return err
	}
	for _, s := range sessions {
		go drain(s)
	}

	time.Sleep(3 * time.Second)
	open := sumGauge(cfg.metrics, "chat_ws_connections")
	rss := sumGauge(cfg.metrics, "process_resident_memory_bytes")
	goroutines := sumGauge(cfg.metrics, "go_goroutines")
	fmt.Printf("server: %.0f open connections, RSS %.1f MiB (+%.1f MiB), %.0f goroutines (+%.0f)\n",
		open, rss/(1<<20), (rss-rssBefore)/(1<<20), goroutines, goroutines-goroutinesBefore)
	if open > 0 {
		fmt.Printf("≈ %.1f KiB RSS and %.1f goroutines per connection\n", (rss-rssBefore)/open/1024, (goroutines-goroutinesBefore)/open)
	}

	fmt.Printf("holding for %v…\n", cfg.hold)
	select {
	case <-ctx.Done():
	case <-time.After(cfg.hold):
	}
	var reconnects int64
	for _, s := range sessions {
		reconnects += s.Reconnects.Load()
	}
	fmt.Printf("reconnects while holding: %d\n", reconnects)

	return nil
}

type tracked struct {
	conversation int64
	sender       *chatclient.Session
	receiver     *chatclient.Session
	received     atomic.Int64
	sent         atomic.Int64
	acked        atomic.Int64
}

type result struct {
	sent, acked, received int64
	elapsed               time.Duration
}

// throughput pairs users into 1–1 conversations, sender and receiver on
// different nodes, and measures send→receive latency. With chaos, it kills
// a gateway mid-run and then checks every acknowledged message arrived.
func throughput(ctx context.Context, cfg config, chaos bool) (result, error) {
	if cfg.users%2 != 0 {
		cfg.users++
	}
	clients, err := register(ctx, cfg)
	if err != nil {
		return result{}, err
	}

	pairs := make([]*tracked, cfg.users/2)
	parallel(len(pairs), cfg.concurrency, func(i int) {
		sender, receiver := clients[2*i], clients[2*i+1]
		conv, err := sender.Direct(ctx, receiver.User.ID)
		if err != nil {
			panic(err)
		}
		pairs[i] = &tracked{conversation: conv.ID}
	})

	sessions, err := open(ctx, cfg, clients, nil)
	defer closeAll(sessions)
	if err != nil {
		return result{}, err
	}
	for i, p := range pairs {
		p.sender, p.receiver = sessions[2*i], sessions[2*i+1]
		go drain(p.sender)
	}

	var mu sync.Mutex
	var lat latencies
	for _, p := range pairs {
		go func() {
			for e := range p.receiver.Events() {
				if e.Kind != chatclient.Delivered || e.Message.ConversationID != p.conversation {
					continue
				}
				p.received.Add(1)
				d := time.Since(e.Message.CreatedAt)
				mu.Lock()
				lat = append(lat, d)
				mu.Unlock()
			}
		}()
	}

	if chaos {
		if cfg.killCmd == "" {
			return result{}, fmt.Errorf("chaos needs -kill-cmd")
		}
		time.AfterFunc(cfg.killAfter, func() {
			fmt.Printf("chaos: running %q\n", cfg.killCmd)
			out, err := exec.Command("sh", "-c", cfg.killCmd).CombinedOutput()
			fmt.Printf("chaos: kill done (err=%v) %s\n", err, out)
		})
	}

	fmt.Printf("sending: %d senders × %.1f msg/s for %v (target %.0f msg/s)\n", len(pairs), cfg.rate, cfg.duration, float64(len(pairs))*cfg.rate)
	started := time.Now()
	sendCtx, stop := context.WithTimeout(ctx, cfg.duration)
	var senders sync.WaitGroup
	for _, p := range pairs {
		senders.Go(func() { send(sendCtx, ctx, p, cfg.rate) })
	}
	go progress(sendCtx, pairs)
	senders.Wait()
	stop()
	sendTime := time.Since(started)

	var res result
	deadline := time.Now().Add(cfg.settle)
	for {
		res = totals(pairs)
		if res.received >= res.acked || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	res.elapsed = sendTime

	fmt.Printf("sent=%d acked=%d received=%d in %v → %.0f msg/s stored\n", res.sent, res.acked, res.received,
		sendTime.Round(time.Millisecond), float64(res.acked)/sendTime.Seconds())
	mu.Lock()
	lat.report("e2e latency (stored → receiver)")
	mu.Unlock()

	var reconnects, gaps, dups int64
	for _, s := range sessions {
		reconnects += s.Reconnects.Load()
		gaps += s.Gaps.Load()
		dups += s.Duplicates.Load()
	}
	fmt.Printf("client stats: reconnects=%d gaps_resynced=%d duplicates_dropped=%d\n", reconnects, gaps, dups)

	lost := res.acked - res.received
	if chaos || lost != 0 {
		fmt.Printf("LOST MESSAGES: %d\n", lost)
	}
	if lost != 0 {
		return res, fmt.Errorf("%d acknowledged messages never arrived", lost)
	}

	return res, nil
}

// send keeps one sender at its rate until sendCtx ends. A send in flight
// when sending stops still waits for its ack (on ctx), so "acked" counts
// every message the server confirmed storing.
func send(sendCtx, ctx context.Context, p *tracked, rate float64) {
	ticker := time.NewTicker(time.Duration(float64(time.Second) / rate))
	defer ticker.Stop()
	for i := 0; ; i++ {
		select {
		case <-sendCtx.Done():
			return
		case <-ticker.C:
		}
		p.sent.Add(1)
		ackCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		_, err := p.sender.Send(ackCtx, p.conversation, fmt.Sprintf("load %d", i))
		cancel()
		if err == nil {
			p.acked.Add(1)
		}
	}
}

func totals(pairs []*tracked) result {
	var r result
	for _, p := range pairs {
		r.sent += p.sent.Load()
		r.acked += p.acked.Load()
		r.received += p.received.Load()
	}

	return r
}

func progress(ctx context.Context, pairs []*tracked) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var previous int64
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r := totals(pairs)
			fmt.Printf("  … acked=%d received=%d (%.0f msg/s)\n", r.acked, r.received, float64(r.acked-previous)/5)
			previous = r.acked
		}
	}
}

// bigGroup puts every user in one group, sends one message and measures
// how long until each online member holds it.
func bigGroup(ctx context.Context, cfg config) error {
	clients, err := register(ctx, cfg)
	if err != nil {
		return err
	}
	var ids []int64
	for _, c := range clients[1:] {
		ids = append(ids, c.User.ID)
	}
	group, err := clients[0].Group(ctx, "big group", ids)
	if err != nil {
		return err
	}
	fmt.Printf("group %d with %d members\n", group.ID, len(clients))

	sessions, err := open(ctx, cfg, clients, func(int) chatclient.Options {
		return chatclient.Options{EventBuffer: 64, Cursors: map[int64]int64{group.ID: group.LastSeq}}
	})
	defer closeAll(sessions)
	if err != nil {
		return err
	}

	arrived := make(chan time.Duration, len(sessions))
	var sentAt atomic.Int64
	for _, s := range sessions[1:] {
		go func() {
			for e := range s.Events() {
				if e.Kind == chatclient.Delivered && e.Message.ConversationID == group.ID && e.Message.Seq > group.LastSeq {
					arrived <- time.Since(time.Unix(0, sentAt.Load()))
				}
			}
		}()
	}
	go drain(sessions[0])

	time.Sleep(time.Second)
	sentAt.Store(time.Now().UnixNano())
	if _, err := sessions[0].Send(ctx, group.ID, "hello everyone"); err != nil {
		return err
	}

	var lat latencies
	timeout := time.After(30 * time.Second)
	for len(lat) < len(sessions)-1 {
		select {
		case d := <-arrived:
			lat = append(lat, d)
		case <-timeout:
			fmt.Printf("timed out: %d of %d members got the message\n", len(lat), len(sessions)-1)
			lat.report("time to member")
			return fmt.Errorf("not every member got the message")
		}
	}
	lat.report(fmt.Sprintf("time until each of %d online members had the message", len(lat)))

	return nil
}

func drain(s *chatclient.Session) {
	for range s.Events() {
	}
}

func closeAll(sessions []*chatclient.Session) {
	var wg sync.WaitGroup
	for _, s := range sessions {
		if s != nil {
			wg.Go(s.Close)
		}
	}
	wg.Wait()
}
