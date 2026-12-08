# Runbooks

Mỗi alert trong `deploy/prometheus/rules.yml` có trường `runbook` trỏ tới một file ở đây.

| Runbook | Alert |
|---|---|
| [delivery-latency.md](delivery-latency.md) | `ChatDeliveryLatencyBudgetBurnFast/Slow` |
| [send-errors.md](send-errors.md) | `ChatSendErrorBudgetBurnFast/Slow` |
| [pipeline-lag.md](pipeline-lag.md) | `ChatOutboxLagging`, `ChatFanoutBehind` |
| [gateway.md](gateway.md) | `ChatSlowConsumerDisconnects`, `ChatNoGatewayConnections`, rollout/drain, gateway OOM |
| [database.md](database.md) | Postgres chậm/đầy, khôi phục từ backup |
| [valkey-kafka.md](valkey-kafka.md) | Valkey hoặc Redpanda mất |

Lệnh chung (namespace `chat`):

```bash
kubectl -n chat get pods -o wide
kubectl -n chat logs deploy/<chat-gateway|chat-relay|chat-fanout|chat-worker> --since=15m
kubectl -n chat port-forward deploy/chat-gateway 9100   # rồi curl localhost:9100/metrics | grep ^chat_
```

Nguyên tắc: **tin đã nhận `sent` luôn nằm trong Postgres**. Mọi sự cố ở relay, Kafka, fanout, Valkey hay gateway chỉ làm *chậm* việc giao tin, không làm *mất* tin. Client sẽ sync khi kết nối lại. Ưu tiên khôi phục, không cần "cứu" dữ liệu.
