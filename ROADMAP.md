# Chat Application (Go): Roadmap

> Hệ thống chat realtime (1–1 và nhóm), tập trung vào phần khó nhất: **đảm bảo tin nhắn tới nơi**. Không mất, không trùng, đúng thứ tự trong mỗi cuộc hội thoại, đồng bộ lại khi mất mạng, và chạy được trên nhiều node WebSocket.
> Theo phong cách `ticket-booking`: mọi tuyên bố đều có test hoặc benchmark, mỗi quyết định lớn có ADR.

Module: `github.com/huydevct/chat-go`

---

## 1. Mục tiêu đo được (definition of done)

| Chỉ số | Mục tiêu | Cách chứng minh |
|---|---|---|
| Kết nối đồng thời | **≥ 100.000 WebSocket** trên cụm 3 node gateway (≈ 33k/node), RAM/kết nối được đo | `make loadtest-connections` |
| Độ trễ gửi tin | p99 **< 100 ms** từ người gửi tới người nhận online (khác node gateway) | k6 + metrics `message_e2e_latency` |
| Thông lượng | **≥ 20.000 tin/s** trên toàn cụm | `make loadtest-throughput` |
| Không mất tin | Kill 1 gateway node khi đang có 30k kết nối → client tự kết nối lại + đồng bộ → **0 tin bị mất** | `make chaos-gateway` |
| Không trùng tin | Client gửi lại cùng `client_msg_id` 3 lần → server lưu **1 bản** | test e2e |
| Đúng thứ tự | Mỗi cuộc hội thoại có `seq` tăng liên tục, client nhận đúng thứ tự kể cả khi đồng bộ lại | property test |
| Nhóm lớn | Nhóm 5.000 thành viên: 1 tin tới mọi người online trong < 1 giây | `make loadtest-biggroup` |

---

## 2. Kiến trúc dự kiến

```mermaid
flowchart LR
  c1([Client A]) -- WebSocket --> gw1[gateway-1]
  c2([Client B]) -- WebSocket --> gw2[gateway-2]
  gw1 -- gRPC SendMessage --> chat[chat-svc]
  chat --> pg[(PostgreSQL<br/>messages partition theo conversation)]
  chat -- message.created (outbox) --> kafka[(Redpanda<br/>partition theo conversation_id)]
  kafka --> fanout[fanout-worker]
  fanout --> reg[(Valkey<br/>user → gateway node<br/>presence)]
  fanout -- deliver --> gw2
  gw2 --> c2
  fanout -- user offline --> push[push-worker<br/>FCM/APNs mock]
```

| Thành phần | Vai trò |
|---|---|
| `gateway` | Giữ kết nối WebSocket (stateless về dữ liệu), xác thực JWT, heartbeat, đăng ký `user → node` vào Valkey, nhận ack từ client. |
| `chat-svc` | Lưu tin nhắn: kiểm tra quyền, **chống trùng theo `client_msg_id`**, cấp `seq` theo cuộc hội thoại, ghi outbox. API đồng bộ `GET /conversations/{id}/messages?after_seq=`. |
| `fanout-worker` | Đọc Kafka, tìm gateway của từng thành viên, đẩy tin tới đúng node. Nhóm lớn dùng chiến lược riêng (xem ADR). |
| `presence` | Online/offline/last seen bằng TTL heartbeat; đang gõ (typing) gửi kiểu best-effort, không lưu. |
| `push-worker` | Thành viên offline → push notification (mock FCM/APNs), gộp nhiều tin thành 1 thông báo. |

**Stack:** Go, PostgreSQL (pgx, sqlc, goose; partition theo hash `conversation_id`), Valkey (registry, presence, pub/sub), Redpanda (franz-go), gRPC + Protobuf, WebSocket (`coder/websocket` hoặc `gobwas/ws` cho tiết kiệm RAM), OpenTelemetry, Prometheus, Grafana, k6, Kubernetes (k3s, Argo CD).

---

## 3. Các quyết định thiết kế cần viết ADR

1. **Mô hình đảm bảo tới nơi:** at-least-once phía server + chống trùng phía client (`client_msg_id`) → hiển thị đúng 1 lần. Ack 2 tầng: server ack (đã lưu) và delivery ack (người nhận đã nhận).
2. **Cấp `seq` theo hội thoại:** `UPDATE conversations SET last_seq = last_seq + 1 RETURNING` (khoá dòng) vs `INCR` của Valkey. Đo độ tranh chấp ở nhóm đông người cùng gửi.
3. **Định tuyến giữa các gateway:** registry `user → node` trong Valkey + kênh riêng cho từng node (Valkey pub/sub hoặc topic Kafka cho từng node) vs broadcast. Xử lý registry bị cũ khi node chết.
4. **Fan-out khi ghi vs khi đọc:** nhóm nhỏ fan-out khi ghi (push tới từng người); nhóm lớn (> 500) chỉ đẩy "có tin mới tới seq N", client tự kéo về.
5. **Đồng bộ khi kết nối lại:** client gửi `last_seq` của từng hội thoại → server trả phần còn thiếu (phân trang). Có `sync_token` cho danh sách hội thoại.
6. **Read receipt dạng watermark:** lưu `last_read_seq` cho mỗi (user, conversation) thay vì trạng thái từng tin; gộp update (debounce).
7. **Lưu trữ:** Postgres partition theo hash → khi cần scale mới chuyển sang ScyllaDB/Cassandra (ghi lại tiêu chí chuyển).
8. **Backpressure và client chậm:** buffer giới hạn cho mỗi kết nối; đầy thì đóng kết nối và để client tự đồng bộ lại, không để gateway hết RAM.
9. **Tối ưu bộ nhớ cho mỗi kết nối:** goroutine-per-conn vs epoll (`gobwas/ws` + netpoll). Đo RAM/kết nối.
10. **Bảo mật:** JWT ngắn hạn + refresh token; rate limit gửi tin theo user (token bucket); giới hạn kích thước tin; (tuỳ chọn) mã hoá end-to-end ngoài phạm vi.

---

## 4. Lộ trình theo giai đoạn

### Phase 0: Khung dự án (≈ 3 ngày)
- [ ] `go.work`: `services/{gateway,chat,fanout,push}`, `pkg/`, `proto/`, `loadtest/`, `cmd/chatcli` (client CLI để demo)
- [ ] `compose.yaml`: Postgres, Valkey, Redpanda, Prometheus, Grafana, Tempo; Makefile; CI (lint, test, govulncheck, buf)
- [ ] Dùng lại `pkg` auth/JWT, observability và lỗi RFC 9457 từ `ticket-booking`

### Phase 1: Chat 1–1 trên 1 node (≈ 1 tuần)
- [ ] Đăng ký/đăng nhập, tạo hội thoại 1–1
- [ ] WebSocket: gửi tin → lưu (chống trùng `client_msg_id`, cấp `seq`) → server ack → đẩy cho người nhận → delivery ack
- [ ] API lịch sử và đồng bộ `after_seq`
- [ ] Test e2e: gửi lại trùng, mất kết nối giữa chừng, nhận đúng thứ tự

### Phase 2: Nhiều node gateway (≈ 1 tuần)
- [ ] Registry `user → node` trong Valkey có TTL; định tuyến tin giữa các node
- [ ] Outbox → Kafka → `fanout-worker`
- [ ] Client tự kết nối lại (exponential backoff + jitter) và đồng bộ
- [ ] **Chaos:** kill 1 gateway → 0 tin mất (so tổng tin gửi và tổng tin nhận theo `seq`)

### Phase 3: Nhóm, presence, receipts (≈ 1 tuần)
- [ ] Nhóm: thêm/bớt thành viên, quyền admin; tin hệ thống ("A đã thêm B")
- [ ] Fan-out khi ghi cho nhóm nhỏ, fan-out khi đọc cho nhóm lớn (ADR-4)
- [ ] Presence (online / last seen), typing indicator
- [ ] Read receipt dạng watermark + đếm số tin chưa đọc
- [ ] Push notification cho người offline (mock), gộp thông báo

### Phase 4: Hiệu năng (≈ 1 tuần)
- [ ] Load test 100k kết nối (công cụ sinh kết nối viết bằng Go, chạy nhiều IP nguồn để không hết port)
- [ ] So sánh goroutine-per-conn vs netpoll: RAM/kết nối, CPU
- [ ] Đo độ trễ e2e p99, thông lượng 20k tin/s; tối ưu batch insert và nén WebSocket
- [ ] Nhóm 5.000 người

### Phase 5: Production + tài liệu (≈ 1 tuần)
- [ ] k3s + Argo CD; gateway chạy StatefulSet hoặc Deployment, có graceful drain khi rollout (báo client chuyển node trước khi tắt)
- [ ] HPA theo số kết nối; PDB; NetworkPolicy
- [ ] SLO: độ trễ gửi tin, tỉ lệ tin tới nơi; cảnh báo burn-rate
- [ ] README có bảng **Measured** + GIF 2 client CLI chat qua 2 node khác nhau; `docs/adr/`, runbooks

**Tổng thời gian ước tính:** 5–6 tuần (làm ngoài giờ).

---

## 5. Ngoài phạm vi
- Gọi thoại/video (WebRTC), mã hoá end-to-end, gửi file lớn (chỉ hỗ trợ ảnh nhỏ qua presigned URL lên R2/MinIO).
- UI web hoàn chỉnh (chỉ có client CLI và trang demo tối giản).

## 6. Bullet dự kiến cho CV (điền số thật sau khi đo)
- Built a multi-node chat backend in Go: **X k concurrent WebSockets** across N gateways (**Y KB/connection**), p99 delivery **Z ms**, **W k msg/s**.
- Delivery guarantees: per-conversation sequence numbers, client-ID dedup, two-level acks and resync on reconnect, **0 messages lost** when a gateway node was killed under load.
- Hybrid fan-out (push for small groups, pull for groups of 5,000), watermark read receipts, presence via TTL heartbeats; runs on k3s + Argo CD with SLO alerts.
