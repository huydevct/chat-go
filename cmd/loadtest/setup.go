package main

import (
	"bufio"
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"app/chatclient"
)

// register creates n users, spread over the nodes, in parallel.
func register(ctx context.Context, cfg config) ([]*chatclient.Client, error) {
	run := rand.Int64N(1 << 40)
	clients := make([]*chatclient.Client, cfg.users)
	var failed atomic.Int64
	var firstErr atomic.Value

	started := time.Now()
	parallel(cfg.users, cfg.concurrency, func(i int) {
		c := chatclient.New(cfg.nodes[i%len(cfg.nodes)])
		c.HTTP.Transport = transport
		for j := 1; j < len(cfg.nodes); j++ {
			c.Endpoints = append(c.Endpoints, cfg.nodes[(i+j)%len(cfg.nodes)])
		}
		err := c.Register(ctx, fmt.Sprintf("load-%d", i), fmt.Sprintf("lt-%d-%d@load.test", run, i), "password123")
		if err != nil {
			failed.Add(1)
			firstErr.CompareAndSwap(nil, err)
		}
		clients[i] = c
	})
	if n := failed.Load(); n > 0 {
		return nil, fmt.Errorf("%d registrations failed, first: %v", n, firstErr.Load())
	}
	fmt.Printf("registered %d users in %v\n", cfg.users, time.Since(started).Round(time.Millisecond))

	return clients, nil
}

// open connects a session for every client and waits until all are up.
func open(ctx context.Context, cfg config, clients []*chatclient.Client, opts func(i int) chatclient.Options) ([]*chatclient.Session, error) {
	sessions := make([]*chatclient.Session, len(clients))
	started := time.Now()
	var failed atomic.Int64
	parallel(len(clients), cfg.concurrency, func(i int) {
		o := chatclient.Options{EventBuffer: 65536}
		if opts != nil {
			o = opts(i)
		}
		sessions[i] = clients[i].Open(ctx, o)
		wait, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := sessions[i].WaitConnected(wait); err != nil {
			failed.Add(1)
		}
	})
	if n := failed.Load(); n > 0 {
		return sessions, fmt.Errorf("%d of %d connections failed", n, len(clients))
	}
	fmt.Printf("connected %d sessions in %v\n", len(clients), time.Since(started).Round(time.Millisecond))

	return sessions, nil
}

func parallel(n, workers int, fn func(i int)) {
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range max(workers, 1) {
		wg.Go(func() {
			for i := range jobs {
				fn(i)
			}
		})
	}
	for i := range n {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
}

var transport = &http.Transport{MaxIdleConnsPerHost: 256, IdleConnTimeout: 90 * time.Second}

// gauge reads one unlabelled metric from a Prometheus text endpoint.
func gauge(url, name string) (float64, error) {
	res, err := http.Get(url)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()

	lines := bufio.NewScanner(res.Body)
	for lines.Scan() {
		line := lines.Text()
		if strings.HasPrefix(line, name+" ") {
			return strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, name)), 64)
		}
	}

	return 0, fmt.Errorf("%s not found at %s", name, url)
}

func sumGauge(urls []string, name string) float64 {
	var total float64
	for _, url := range urls {
		v, err := gauge(url, name)
		if err == nil {
			total += v
		}
	}

	return total
}

type latencies []time.Duration

func (l latencies) percentile(p float64) time.Duration {
	if len(l) == 0 {
		return 0
	}
	sorted := slices.Clone(l)
	slices.Sort(sorted)
	index := int(float64(len(sorted)-1) * p)

	return sorted[index]
}

func (l latencies) report(label string) {
	fmt.Printf("%s: n=%d p50=%v p95=%v p99=%v max=%v\n", label, len(l),
		l.percentile(.50).Round(time.Microsecond), l.percentile(.95).Round(time.Microsecond),
		l.percentile(.99).Round(time.Microsecond), l.percentile(1).Round(time.Microsecond))
}
