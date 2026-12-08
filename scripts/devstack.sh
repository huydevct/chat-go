#!/usr/bin/env bash
# Runs a local multi-node chat-go: two gateway nodes, outbox:relay,
# fanout:work and queue:work, from one binary (bin/app).
#   scripts/devstack.sh start|stop|restart|status
#   scripts/devstack.sh kill gw-b     # SIGKILL one process (chaos)
# Ports: gw-a :8100, gw-b :8101; metrics: relay :9101, fanout :9102,
# gw-a :9103, gw-b :9104, queue :9105.
set -euo pipefail
cd "$(dirname "$0")/.."

RUN=storage/framework/devstack
LOGS=storage/logs/devstack
mkdir -p "$RUN" "$LOGS" bin

start_one() {
  local name=$1; shift
  if [[ -f $RUN/$name.pid ]] && kill -0 "$(cat "$RUN/$name.pid")" 2>/dev/null; then
    echo "$name already running"; return
  fi
  env "$@" > "$LOGS/$name.log" 2>&1 &
  echo $! > "$RUN/$name.pid"
  echo "started $name (pid $!)"
}

start() {
  go build -o bin/app .
  ./bin/app migrate --force >/dev/null
  ./bin/app kafka:topic >/dev/null
  start_one gw-a   NODE_ID=gw-a METRICS_ADDR=:9103 ./bin/app serve --port=8100
  start_one gw-b   NODE_ID=gw-b METRICS_ADDR=:9104 ./bin/app serve --port=8101
  start_one relay  METRICS_ADDR=:9101 ./bin/app outbox:relay
  start_one fanout METRICS_ADDR=:9102 ./bin/app fanout:work
  start_one queue  METRICS_ADDR=:9105 ./bin/app queue:work
  for port in 8100 8101; do
    for _ in $(seq 50); do curl -fs "localhost:$port/up" >/dev/null && break; sleep 0.1; done
  done
}

stop() {
  for f in "$RUN"/*.pid; do
    [[ -e $f ]] || continue
    kill -TERM "$(cat "$f")" 2>/dev/null || true
    rm -f "$f"
  done
  sleep 1
}

case "${1:-}" in
  start) start ;;
  stop) stop ;;
  restart) stop; start ;;
  status) for f in "$RUN"/*.pid; do [[ -e $f ]] && { n=$(basename "$f" .pid); kill -0 "$(cat "$f")" 2>/dev/null && echo "$n up" || echo "$n down"; }; done ;;
  kill) kill -KILL "$(cat "$RUN/$2.pid")" && rm -f "$RUN/$2.pid" && echo "killed $2" ;;
  *) echo "usage: $0 start|stop|restart|status|kill NAME"; exit 2 ;;
esac
