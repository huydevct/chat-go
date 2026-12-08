# Runbook: Gateway

## `ChatNoGatewayConnections`: không có kết nối nào

1. `curl -sI https://chat.example.com/up`
   - Lỗi 5xx hoặc 1033 từ Cloudflare → tunnel hoặc ingress hỏng: `kubectl -n chat logs deploy/cloudflared`, kiểm tra Secret `cloudflared`, trạng thái tunnel trên dashboard.
   - 200 → `/ws` bị chặn: thử `websocat "wss://chat.example.com/ws?token=…"`. Kiểm tra WAF/Rate limiting rule, `WS_ALLOWED_ORIGINS` (lỗi 403), JWT secret vừa đổi (401).
2. `kubectl -n chat get pods -l app.kubernetes.io/name=chat-gateway`: có pod Ready không?
3. Log `registry unavailable` → Valkey hỏng ([valkey-kafka.md](valkey-kafka.md)).

## `ChatSlowConsumerDisconnects`

Kết nối bị đóng 1013 vì buffer 256 frame đầy.

- Tập trung ở một node: CPU của node đó (write loop không kịp). Scale, hoặc kiểm tra noisy neighbour.
- Rải đều: client trên mạng yếu nhận nhóm sôi động. Cân nhắc hạ `FANOUT_BIG_GROUP`, hoặc tăng `WS_SEND_BUFFER` (đánh đổi RAM).
- Một vài user lặp lại liên tục: client lỗi không đọc socket. Liên hệ đội client.

## Gateway OOM / RSS cao

- `process_resident_memory_bytes / chat_ws_connections` nên ≈ 50 KiB. Cao bất thường thì nghi rò goroutine (`go_goroutines` ≫ 3 × số kết nối).
- Giảm số kết nối mỗi pod: hạ target HPA (`averageValue`) hoặc tăng `minReplicas`.
- `SERVER_MAX_CONNECTIONS` chặn cứng số socket mỗi pod. Vượt mức này thì kết nối mới phải chờ.

## Rollout bị kẹt / client reconnect ồ ạt

- Kiểm tra `terminationGracePeriodSeconds (45) > preStop (3) + WS_DRAIN_WINDOW + SERVER_SHUTDOWN_TIMEOUT`.
- Spike CPU khi rollout: tăng `WS_DRAIN_WINDOW` (ví dụ 30 s, nhớ tăng grace period theo), giữ `maxSurge: 1`.
- Khôi phục: `kubectl -n chat rollout undo deploy/chat-gateway` (Argo CD: revert commit).

## Một node "ma" trong registry

Node chết thì route của nó bị bỏ qua sau 15 s (`node:alive` hết TTL) và được dọn dần khi fan-out gặp. Kiểm tra:

```bash
kubectl -n chat exec deploy/valkey -- valkey-cli --scan --pattern 'node:alive:*'
```
