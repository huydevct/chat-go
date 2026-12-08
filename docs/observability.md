# Observability

## Metrics

Mỗi tiến trình mở `/metrics` trên `METRICS_ADDR` (mặc định `:9100`). Cổng này **tách** khỏi cổng HTTP công khai, nên ingress hay Cloudflare không bao giờ chạm tới.

- Gateway (`serve`) và worker (`queue:work`) khởi động listener bằng tick `metrics-listener` (`metrics.ServeOnce`).
- `outbox:relay` và `fanout:work` gọi `metrics.Serve` ngay trong `Run`.

| Metric | Loại | Nhãn | Ý nghĩa |
|---|---|---|---|
| `chat_ws_connections` | gauge | | Kết nối đang mở trên node (HPA dùng) |
| `chat_ws_connections_total` | counter | | Tổng số kết nối đã mở |
| `chat_ws_disconnects_total` | counter | `reason`: `client_closed`, `server_closed`, `network`, `protocol` (lý do đọc lỗi) và thêm `slow_consumer` (đếm lúc buffer đầy, cùng kết nối đó cũng được tính vào một lý do khác khi đóng) | |
| `chat_ws_frames_in_total` | counter | `type` | Frame client gửi lên |
| `chat_frames_delivered_total` | counter | `type` | Frame đã ghi ra socket |
| `chat_messages_stored_total` | counter | | Tin mới được lưu |
| `chat_messages_duplicate_total` | counter | | Lần gửi lại bị chặn vì trùng `client_msg_id` |
| `chat_send_errors_total` | counter | `code` | `rate_limited`, `internal`, `conversation_not_found`… |
| `chat_send_duration_seconds` | histogram | | Thời gian `SendMessage` (transaction) |
| `chat_message_delivery_latency_seconds` | histogram | | **SLI chính:** từ lúc lưu (`created_at`) tới lúc ghi ra socket người nhận |
| `chat_outbox_published_total` | counter | | Dòng outbox đã relay |
| `chat_outbox_lag_seconds` | histogram | | Từ lúc ghi outbox tới lúc publish |
| `chat_fanout_events_total` | counter | `strategy` (`push`/`pull`) | |
| `chat_fanout_recipients_total` | counter | `state` (`online`/`offline`) | |
| `chat_fanout_duration_seconds` | histogram | | Thời gian `fanout.Deliver` |
| `chat_push_notifications_total` | counter | | Push đã gửi (mock) |
| `process_*`, `go_*` | | | Mặc định của client_golang (RSS, goroutine, GC) |

## Dashboard

`deploy/grafana/dashboards/chat-go.json`, tự nạp vào Grafana khi chạy `make observability` (http://localhost:3005). Gồm các panel: kết nối mỗi node, msg/s (stored và duplicate), latency giao tin p50/p95/p99, latency gửi, outbox lag và thời gian fan-out, fan-out theo chiến lược và trạng thái người nhận, disconnect theo lý do, lỗi gửi theo mã, SLO, RSS trên mỗi kết nối.

Trên k8s, nạp cùng file JSON đó vào Grafana của kube-prometheus-stack (ConfigMap có label `grafana_dashboard: "1"`).

## SLO

| SLO | SLI | Mục tiêu | Error budget (30 ngày) |
|---|---|---|---|
| **Delivery latency** | Tỉ lệ tin tới socket người nhận trong ≤ 250 ms (`chat_message_delivery_latency_seconds_bucket{le="0.25"}`) | 99% | 1% số tin |
| **Send success** | Tỉ lệ `send` không lỗi `internal` | 99,9% | 0,1% |

Chọn 250 ms vì đó là một bucket có sẵn của histogram, nên có thể so trực tiếp. Mục tiêu nội bộ p99 < 100 ms được theo dõi trên dashboard. Còn SLO dùng để cảnh báo cần có biên an toàn.

## Cảnh báo (multi-window, multi-burn-rate)

Theo Google SRE Workbook (chương 5), file nằm ở `deploy/prometheus/rules.yml` (compose) và `deploy/k8s/components/monitoring/rules.yaml` (PrometheusRule):

| Alert | Điều kiện | Mức | Ý nghĩa |
|---|---|---|---|
| `ChatDeliveryLatencyBudgetBurnFast` | burn > 14,4× trên cả 1 h **và** 5 m | page | Hết 2% budget mỗi giờ, cạn budget trong ~2 ngày |
| `ChatDeliveryLatencyBudgetBurnSlow` | > 6× trên 6 h và 30 m | ticket | |
| `ChatSendErrorBudgetBurnFast/Slow` | tương tự, budget 0,1% | page/ticket | |
| `ChatOutboxLagging` | p99 outbox lag > 2 s trong 5 m | page | Relay chết hoặc Kafka chậm |
| `ChatFanoutBehind` | publish − fan-out > 50/s trong 10 m | page | Consumer lag tăng dần |
| `ChatSlowConsumerDisconnects` | > 5/s trong 10 m | ticket | Mạng client xấu, hoặc gateway quá tải CPU |
| `ChatNoGatewayConnections` | tổng kết nối = 0 trong 5 m | page | Ingress/Tunnel hỏng |

Các recording rule `chat:delivery_slow_ratio:rate{5m,30m,1h,6h}` và `chat:send_error_ratio:rate…` giúp alert và dashboard truy vấn rẻ hơn. Mỗi alert có link `runbook` trỏ tới [runbooks/](runbooks/README.md).

## Log

`slog` của Go, ghi ra stderr (`LOG_CHANNEL=stderr`). Thu thập bằng Loki/Promtail hoặc stack log của cluster. Các log quan trọng:

- `gateway node started`
- `draining gateway node`
- `partitions assigned/revoked/lost`
- `handle record, retrying`
- `send message` (lỗi `internal`)
- `kafka client did not close in time`

## Tracing

Compose có Tempo (OTLP HTTP :4318) và Grafana đã khai báo datasource Tempo. Code **chưa** xuất trace. Hướng làm: bọc `chat.SendMessage`, `outbox.RelayOnce`, `fanout.Deliver` bằng span OpenTelemetry, và truyền trace context qua header của bản ghi Kafka và qua trường `Envelope`.
