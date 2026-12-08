# Runbook: Delivery latency (SLO 99% ≤ 250 ms)

**Alert:** `ChatDeliveryLatencyBudgetBurnFast` (page), `…Slow` (ticket).
**SLI:** `chat_message_delivery_latency_seconds`, từ lúc tin được lưu tới lúc ghi ra socket người nhận.

## Chẩn đoán: tìm chặng chậm

Đường đi: commit → **outbox lag** → Kafka → **fan-out** → Valkey → **gateway buffer** → socket.

1. Grafana dashboard `chat-go`, panel "Outbox lag p99 / fan-out duration p99":
   - Outbox lag cao → [pipeline-lag.md](pipeline-lag.md).
   - Fan-out duration cao → Valkey chậm (`valkey-cli --latency`), hoặc truy vấn thành viên chậm (nhóm lớn, Postgres).
2. Cả hai đều thấp mà latency vẫn cao → nghẽn ở gateway:
   - CPU gateway (`kubectl top pods`). Gần limit thì cần scale (HPA đã chạm `maxReplicas`?).
   - `chat_ws_disconnects_total{reason="slow_consumer"}` tăng → client hoặc mạng chậm, hoặc gateway không kịp ghi.
   - Log `bad envelope` hoặc goroutine tăng vọt (`go_goroutines`).
3. Chỉ một node chậm (`by (instance)`) → node đó quá tải hoặc là noisy neighbour. `kubectl delete pod` để nó drain sang node khác.

## Giảm thiểu

- Scale gateway: `kubectl -n chat scale deploy/chat-gateway --replicas=N` (hoặc nâng `maxReplicas` của HPA).
- Scale fanout (≤ số partition): `kubectl -n chat scale deploy/chat-fanout --replicas=6`.
- Tạm hạ `FANOUT_BIG_GROUP` (ví dụ 200) để nhiều nhóm hơn chuyển sang pull.
- Postgres chậm → [database.md](database.md).

## Sau sự cố

Ghi lại chặng gây chậm và thời gian burn. Nếu là thiếu capacity, cập nhật target của HPA hoặc request CPU.
