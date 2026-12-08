# Runbook: Outbox / fan-out lag

**Alert:** `ChatOutboxLagging` (p99 outbox lag > 2 s), `ChatFanoutBehind` (publish − fan-out > 50/s).

Tin vẫn được lưu và người gửi vẫn nhận `sent`, nhưng người nhận chưa nhận được realtime.

## Outbox lag

```bash
kubectl -n chat logs deploy/chat-relay --since=10m | tail -30
psql "$DATABASE_URL" -c "select count(*), min(created_at) from outbox where published_at is null"
psql "$DATABASE_URL" -c "select pid, state, xact_start, query from pg_stat_activity where query like '%pg_try_advisory_xact_lock%'"
```

| Triệu chứng | Nguyên nhân | Xử lý |
|---|---|---|
| Không pod relay nào log `Relaying outbox…` | Relay chết hoặc CrashLoop | `kubectl -n chat describe pod -l app.kubernetes.io/name=chat-relay` |
| Log `relay: … kafka …` | Redpanda không nhận | [valkey-kafka.md](valkey-kafka.md) |
| Hàng đợi giảm chậm, relay khoẻ | Vượt khả năng một leader | Tăng `--batch` (ví dụ 2000). `FANOUT_DRIVER=direct` **không** giúp, vì vẫn chỉ có một leader và còn làm thêm việc fan-out. Lâu dài: chia outbox theo shard ([performance.md](../performance.md)) |
| Leader treo (transaction mở rất lâu) | Kết nối DB treo | `kubectl delete pod` leader. Advisory lock tự nhả, standby lên thay trong ~1 s |

## Fan-out lag

```bash
kubectl -n chat exec -it sts/redpanda -- rpk group describe fanout     # LAG từng partition
kubectl -n chat logs deploy/chat-fanout --since=10m | grep -E 'retrying|lost|revoked'
```

| Triệu chứng | Xử lý |
|---|---|
| LAG dồn ở vài partition | Hội thoại nóng. Fan-out tuần tự theo partition là thiết kế, nên kiểm tra thời gian `fanout.Deliver` (Valkey hoặc DB chậm) |
| `handle record, retrying` lặp lại | Valkey hoặc Postgres lỗi, fan-out sẽ retry mãi (không bỏ qua). Sửa phụ thuộc, lag tự hết |
| Group liên tục rebalance | Pod bị OOM hoặc restart. Tăng memory limit. Kiểm tra `SessionTimeout` (10 s) |
| Tất cả partition LAG tăng đều | Thiếu consumer: scale `chat-fanout` (tối đa = số partition) |

Sau khi hết lag, client nhận lại tin qua fan-out hoặc sync. Không cần thao tác thủ công.
