// Command loadtest drives chat-go through the real client and reports what
// the roadmap's targets ask for (docs/performance.md):
//
//	loadtest connections -users 30000 -hold 60s      # RAM per connection
//	loadtest throughput  -users 2000 -rate 10 -for 60s  # msg/s and e2e latency
//	loadtest biggroup    -users 5000                  # one message to a group of 5,000
//	loadtest chaos       -users 1000 -kill-after 15s -kill-cmd 'kill $(cat gw-b.pid)'
//
// Register load-test users against a server with BCRYPT_ROUNDS=4, or the
// setup alone spends minutes hashing passwords.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"
)

type config struct {
	nodes       []string
	users       int
	concurrency int
	rate        float64
	duration    time.Duration
	hold        time.Duration
	killAfter   time.Duration
	killCmd     string
	metrics     []string
	settle      time.Duration
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	scenario := os.Args[1]

	var cfg config
	var nodes, metricURLs string
	flags := flag.NewFlagSet(scenario, flag.ExitOnError)
	flags.StringVar(&nodes, "nodes", "http://127.0.0.1:8100,http://127.0.0.1:8101", "gateway base URLs, comma separated; clients spread across them")
	flags.IntVar(&cfg.users, "users", 1000, "number of users (and connections)")
	flags.IntVar(&cfg.concurrency, "concurrency", 50, "parallel registrations and dials")
	flags.Float64Var(&cfg.rate, "rate", 5, "messages per second per sender")
	flags.DurationVar(&cfg.duration, "for", 30*time.Second, "how long senders send")
	flags.DurationVar(&cfg.hold, "hold", 30*time.Second, "how long to hold connections open")
	flags.DurationVar(&cfg.killAfter, "kill-after", 10*time.Second, "chaos: when to run -kill-cmd")
	flags.StringVar(&cfg.killCmd, "kill-cmd", "", "chaos: shell command that kills one gateway node")
	flags.StringVar(&metricURLs, "metrics", "http://127.0.0.1:9103/metrics,http://127.0.0.1:9104/metrics", "gateway metrics URLs (METRICS_ADDR) to read RSS and connection gauges from")
	flags.DurationVar(&cfg.settle, "settle", 30*time.Second, "how long receivers may take to converge after sending stops")
	_ = flags.Parse(os.Args[2:])

	cfg.nodes = strings.Split(nodes, ",")
	cfg.metrics = splitNonEmpty(metricURLs)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	var err error
	switch scenario {
	case "connections":
		err = connections(ctx, cfg)
	case "throughput":
		_, err = throughput(ctx, cfg, false)
	case "chaos":
		_, err = throughput(ctx, cfg, true)
	case "biggroup":
		err = bigGroup(ctx, cfg)
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func splitNonEmpty(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}

	return out
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: loadtest connections|throughput|biggroup|chaos [flags]")
	os.Exit(2)
}
