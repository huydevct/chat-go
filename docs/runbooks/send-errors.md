# Runbook: Send errors (SLO 99,9% send thành công)

**Alert:** `ChatSendErrorBudgetBurnFast/Slow`, đếm `chat_send_errors_total{code="internal"}`.

`internal` nghĩa là `chat.SendMessage` trả lỗi không phải lỗi miền, gần như luôn là lỗi DB.

## Chẩn đoán

```bash
kubectl -n chat logs deploy/chat-gateway --since=10m | grep 'send message' | tail -20
```

| Thông điệp | Nguyên nhân | Xử lý |
|---|---|---|
| `connection refused` / `timeout` tới Postgres | DB chết, failover, hoặc mạng | [database.md](database.md) |
| `too many clients` / `remaining connection slots` | Tổng pool vượt `max_connections` | Giảm `DB_MAX_CONNECTIONS` hoặc số replica, tăng `max_connections`, đặt PgBouncer |
| `deadlock detected` / `could not serialize` lặp lại | Tranh chấp bất thường (đã retry 3 lần) | Xem `pg_stat_activity`, tìm transaction dài đang giữ khoá `conversations` |
| `context deadline exceeded` | Transaction quá chậm (khoá nóng ở một nhóm khổng lồ) | Xem [ADR-2](../adr/0002-per-conversation-seq.md). Tìm hội thoại nóng: `select conversation_id, count(*) from messages where created_at > now() - interval '1 minute' group by 1 order by 2 desc limit 5` |

Client tự gửi lại khi gặp `internal` với cùng `client_msg_id`, nên người dùng chỉ thấy chậm, không thấy trùng.

`rate_limited` **không** tính vào SLO. Nếu nó tăng mạnh, kiểm tra client lỗi đang gửi vòng lặp, hoặc nới `WS_SEND_RATE`.
