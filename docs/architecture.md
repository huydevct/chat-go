# System design

## 1. Mục tiêu và ràng buộc

Lấy từ `ROADMAP.md`:

| Mục tiêu | Ý nghĩa với thiết kế |
|---|---|
| ≥ 100k kết nối WebSocket trên 3 gateway | RAM/kết nối phải nhỏ (đo được ~48 KiB) và gateway không giữ dữ liệu, chỉ giữ socket |
| p99 giao tin < 100 ms | Đường nóng không được có bước chờ theo lô dài. Relay poll mỗi 10 ms, Kafka linger 1 ms |
| ≥ 20k msg/s | Ghi tin phải ít round-trip, partition theo hội thoại, mở rộng ngang được |
| 0 tin mất khi kill gateway | Không bao giờ coi tin là "đã gửi" trước khi commit. Client tự gửi lại và tự sync |
| Chống trùng theo `client_msg_id` | Ràng buộc unique `(conversation_id, sender_id, client_msg_id)` trong DB |
| `seq` liên tục, có thứ tự theo hội thoại | Cấp seq dưới khoá dòng hội thoại. Kafka key = `conversation_id` |
| Nhóm 5.000 người nhận tin < 1 s | Pipeline Valkey, một lần PUBLISH cho mỗi node, nhóm lớn dùng pull |

## 2. Sơ đồ tổng thể

```mermaid
flowchart LR
  subgraph Clients
    C1[CLI / app / web]:::c
  end
  subgraph Edge
    CF[Cloudflare<br/>Tunnel / proxy]
  end
  subgraph K8s["Cluster (k3s)"]
    direction LR
    GW1[gateway #1<br/>app serve]
    GW2[gateway #2<br/>app serve]
    GW3[gateway #3<br/>app serve]
    RL[relay<br/>app outbox:relay<br/>leader + standby]
    FO[fanout<br/>app fanout:work<br/>consumer group]
    WK[worker<br/>app queue:work]
    SC[scheduler<br/>CronJob schedule:run]
  end
  PG[(PostgreSQL<br/>messages hash ×16<br/>outbox)]
  VK[(Valkey<br/>registry, presence,<br/>pub/sub, queue)]
  RP[(Redpanda<br/>chat.messages ×12)]

  C1 <-- WebSocket / HTTPS --> CF --> GW1 & GW2 & GW3
  GW1 & GW2 & GW3 -- "1 transaction: message + seq + outbox" --> PG
  RL -- "poll outbox (advisory lock)" --> PG
  RL -- "produce key=conversation_id" --> RP
  RP --> FO
  FO -- "members" --> PG
  FO -- "route:u:*, node:alive:* , PUBLISH gw:{node}" --> VK
  VK -- "SUBSCRIBE gw:{node}" --> GW1 & GW2 & GW3
  FO -- "push:pending SETNX + delayed job" --> VK
  VK --> WK
  WK --> PG
  SC --> PG
  classDef c fill:#eef,stroke:#88a
```

## 3. Các tiến trình (role)

Tất cả nằm trong **một binary** `app`, build từ `main.go`. Vai trò được chọn bằng lệnh console của Laravel for Go:

| Role | Lệnh | Số bản | Trạng thái giữ trong RAM | Mở rộng |
|---|---|---|---|---|
| Gateway + API | `app serve` | 3+ (HPA theo kết nối) | Socket đang mở, map `user → conns` | Ngang, không giới hạn |
| Outbox relay | `app outbox:relay` | 2 (1 leader, 1 standby) | Không | Leader duy nhất. Khi cần mở rộng thì chia outbox theo shard (performance.md) |
| Fan-out | `app fanout:work` | ≤ số partition Kafka (12) | Không | Theo partition |
| Queue worker | `app queue:work` | 1+ | Không | Ngang |
| Scheduler | `app schedule:run` (cron mỗi phút) | CronJob | Không | — |
| Migrate | `app migrate --force` | Job trước mỗi rollout | — | — |

Ánh xạ với thành phần trong ROADMAP:

| ROADMAP | Trong code |
|---|---|
| `gateway` | `realtime` (Hub, Conn, router) + `handlers/gateway` |
| `chat-svc` | `chat` (SendMessage, Sync, conversations, receipts) + `handlers/*` REST |
| `fanout-worker` | `fanout` + `stream` + lệnh `fanout:work` |
| `presence` | `realtime.PresenceOf`, `route:u:*`, `lastseen:u:*`, typing frame |
| `push-worker` | `push` (Schedule, NotifyOffline job) + `queue:work` |

ROADMAP định ra gRPC giữa các service. Ở đây chúng là **lời gọi hàm trong cùng tiến trình**: gateway gọi thẳng `chat.SendMessage`. Biên giới giữa các module vẫn được giữ bằng package Go. Lý do nằm ở [ADR-0](adr/0000-laravel-go-modular-monolith.md).

## 4. Đường đi của một tin nhắn

```
client ──send{client_msg_id}──▶ gateway A
gateway A ── BEGIN; SELECT … FOR UPDATE (conversation); INSERT message + UPDATE last_seq
             + INSERT outbox + UPDATE watermark người gửi (1 câu CTE); COMMIT
gateway A ──sent{seq}──▶ client                                   (server ack)
relay      ── SELECT outbox WHERE published_at IS NULL ORDER BY id ─▶ ProduceSync (acks=all)
           ── UPDATE outbox SET published_at                       (at-least-once)
fanout     ── consume partition = hash(conversation_id) ─▶ members (Postgres)
           ── SMEMBERS route:u:{m} (pipeline) ─▶ MGET node:alive:* ─▶ PUBLISH gw:{node} ×N node
gateway B  ── deliverLocal: đẩy frame vào buffer của từng socket của user
client B   ◀─message{seq}──   … ──ack{seq}──▶ gateway B (gom 1 s) ─▶ UPDATE last_delivered_seq
                                                                   ─▶ receipt frame cho người gửi
user offline ─▶ SETNX push:pending:{u}:{c} ─▶ job trễ 5 s ─▶ nếu vẫn offline: push_notifications
```

Chi tiết từng bước có trong [flows.md](flows.md).

## 5. Các bảo đảm và cơ chế giữ chúng

| Bảo đảm | Cơ chế | Nằm ở đâu |
|---|---|---|
| Tin đã được ack thì không mất | `sent` chỉ gửi sau COMMIT. Outbox nằm cùng transaction. Relay chỉ đánh dấu published sau khi Kafka ack (acks=all). Fan-out chỉ commit offset sau khi publish xong | `realtime/conn.go` `send`, `chat/messages.go`, `outbox/outbox.go`, `stream/stream.go` |
| Không ghi trùng | Unique `(conversation_id, sender_id, client_msg_id)` + `ON CONFLICT DO NOTHING`. Gửi lại sẽ nhận về tin gốc (`duplicate: true`) | `chat/messages.go` |
| Không hiển thị trùng | Client bỏ mọi tin có `seq ≤ last_seq` của hội thoại | `chatclient/session.go` `append` |
| Thứ tự trong hội thoại | Seq cấp dưới khoá dòng. Outbox đọc theo `id` (cùng thứ tự commit trong một hội thoại). Kafka key = conversation. Mỗi partition do một goroutine xử lý tuần tự | `chat`, `outbox`, `stream` |
| Phát hiện thiếu tin | Seq liên tục: nhảy từ 7 lên 9 nghĩa là thiếu 8, client sẽ `sync` | `chatclient/session.go` |
| Không mất tin khi node chết | Route cũ bị bỏ qua nhờ `node:alive` (TTL 15 s). Client reconnect, replay các tin pending, rồi sync | `realtime/router.go`, `chatclient` |
| Gateway không hết RAM vì client chậm | Mỗi kết nối có buffer 256 frame. Đầy thì đóng với mã 1013 và client tự sync lại | `realtime/conn.go` `enqueue` |
| Rollout không ồ ạt | SIGTERM → gửi `reconnect` rải đều trong `WS_DRAIN_WINDOW`, kèm `retry_after_ms` ngẫu nhiên | `realtime/hub.go` `Drain` |

## 6. Trạng thái nằm ở đâu

| Dữ liệu | Nơi lưu | Nguồn sự thật? | Mất thì sao |
|---|---|---|---|
| Tin nhắn, hội thoại, thành viên, watermark | Postgres | **Có** | Cần backup / replica |
| Outbox | Postgres | Có, cho tới khi được relay | `outbox:prune` (mỗi giờ) xoá dòng đã publish quá 1 h |
| Log sự kiện `chat.messages` | Redpanda | Không (outbox mới là gốc) | Relay publish lại các dòng chưa đánh dấu |
| `route:u:*`, `node:alive:*` | Valkey | Không | Gateway tự dựng lại: heartbeat 5 s + RepairRoutes 30 s |
| `lastseen:u:*` | Valkey | Không | Chỉ mất thông tin "last seen" |
| Hàng đợi job push, `push:pending:*` | Valkey | Không quan trọng | Mất một thông báo push. Tin vẫn nằm trong DB |
| Socket, buffer gửi | RAM gateway | Không | Client reconnect và sync |

## 7. Vì sao Laravel for Go

- Framework đã có sẵn những thứ dự án cần: router, validation, `db` (pgx pool, transaction có retry khi serialization fail), Redis, queue có `Delay`, scheduler, console command dài hạn có xử lý SIGTERM, `laraveltest` với `RefreshDatabase`, migrations dịch sẵn vào binary, và `/up` health.
- Phần realtime **không** dùng Reverb hay broadcasting của framework, vì cần kiểm soát từng frame, ack và buffer. `routes.Bare` gắn handler `GET /ws` (timeout 0) thẳng vào server của Laravel, đi ngoài nhóm middleware web (session/CSRF).
- Chi tiết các API framework được dùng: [code-guide.md § Laravel for Go](code-guide.md#laravel-for-go-dùng-những-gì).

## 8. Bảo mật

- Access token là JWT HS256, sống 15 phút, không tra DB ở mỗi request (`authn.User` guard). Refresh token là chuỗi ngẫu nhiên, DB chỉ lưu SHA-256 của nó. Mỗi lần dùng sẽ **xoay vòng** (rotate). Nếu một refresh token đã dùng rồi mà bị dùng lại, toàn bộ token của user bị thu hồi (phát hiện token bị đánh cắp).
- Rate limit: auth 20 req/phút/IP. `POST messages` 600/phút. Trên WebSocket mỗi kết nối có token bucket 20 msg/s, burst 40.
- Giới hạn kích thước: body ≤ 4.000 byte, frame WebSocket ≤ 64 KiB, nhóm ≤ 10.000 người.
- Kiểm tra Origin khi nâng cấp lên WebSocket (`WS_ALLOWED_ORIGINS`).
- Metrics chạy trên cổng riêng (`METRICS_ADDR`, mặc định `:9100`), không đi qua ingress. NetworkPolicy chỉ cho namespace `monitoring` scrape.
- Container chạy distroless, nonroot, root FS chỉ đọc, drop mọi capability.
- Ngoài phạm vi: mã hoá đầu-cuối, file lớn.
