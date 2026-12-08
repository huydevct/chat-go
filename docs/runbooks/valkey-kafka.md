# Runbook: Valkey và Redpanda

## Valkey mất / khởi động lại

Tác động:
- Không giao realtime được: fan-out lỗi, `Publish` retry. Kết nối mới nhận lỗi `registry unavailable`.
- Throttle (cache) và hàng đợi push tạm ngưng.
- **Không mất tin**, vì Postgres vẫn nhận ghi và gửi `sent`.

Khi Valkey trở lại (dữ liệu trống):
- Gateway tự `Heartbeat` (5 s) và `RepairRoutes` (30 s), ghi lại toàn bộ route.
- **Pub/sub cần SUBSCRIBE lại**: go-redis tự kết nối lại và subscribe lại kênh `gw:{node}`. Nếu log gateway không có dấu hiệu nhận envelope sau 1 phút, restart rollout gateway (`kubectl -n chat rollout restart deploy/chat-gateway`), vì có drain nên không mất tin.
- Fan-out retry các bản ghi đang dở, và lag tự hết.

## Redpanda mất

- Relay log `relay: … kafka …` và retry mỗi 500 ms. Outbox tích luỹ trong Postgres (partial index nhỏ, không sao).
- Fan-out không nhận được gì. Không có realtime, nhưng tin vẫn được lưu.
- Khôi phục broker. Relay tự đẩy phần tồn, fan-out xử lý tiếp.
- Mất hẳn topic hoặc data: tạo lại (`/app/app kafka:topic`). Offset của group không còn, nên consumer đọc từ đầu topic mới (`ConsumeResetOffset(AtStart)`). Không thiếu tin, vì outbox chưa publish vẫn còn trong Postgres.

**Tạm thời vòng qua Kafka:** đổi `FANOUT_DRIVER=direct` cho relay (patch ConfigMap, restart `chat-relay`) thì relay tự fan-out, không cần Redpanda. Throughput fan-out giới hạn bởi một tiến trình. Nhớ đổi lại sau khi Redpanda khôi phục, rồi scale `chat-fanout` lên.
