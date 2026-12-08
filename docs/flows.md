# Flow hoạt động

Mỗi flow gồm sequence diagram, giải thích từng bước kèm vị trí trong code, và các tình huống lỗi. Tên hàm ghi theo dạng `package.Hàm` (`realtime/conn.go` → `Conn.send`).

Mục lục:
1. [Đăng ký / đăng nhập](#1-đăng-ký--đăng-nhập)
2. [Refresh token xoay vòng và phát hiện dùng lại](#2-refresh-token-xoay-vòng-và-phát-hiện-dùng-lại)
3. [Mở kết nối WebSocket](#3-mở-kết-nối-websocket)
4. [Gửi tin và server ack](#4-gửi-tin-và-server-ack)
5. [Outbox relay](#5-outbox-relay)
6. [Fan-out tới các gateway](#6-fan-out-tới-các-gateway)
7. [Gateway giao tin tới socket](#7-gateway-giao-tin-tới-socket)
8. [Delivery ack, read receipt](#8-delivery-ack-và-read-receipt)
9. [Sync khi kết nối lại / phát hiện thiếu tin](#9-sync)
10. [Gateway chết (crash)](#10-gateway-chết)
11. [Rollout có drain](#11-rollout-có-drain)
12. [Client chậm (backpressure)](#12-client-chậm-backpressure)
13. [Push notification cho người offline](#13-push-notification)
14. [Nhóm: tạo, thêm, xoá, rời](#14-nhóm)
15. [Presence và typing](#15-presence-và-typing)
16. [Gửi tin qua HTTP](#16-gửi-tin-qua-http)

---

## 1. Đăng ký / đăng nhập

```mermaid
sequenceDiagram
  participant C as Client
  participant G as Gateway (HTTP)
  participant DB as Postgres
  C->>G: POST /api/auth/register {name,email,password}
  G->>G: ThrottleAuth (20/phút/IP), r.Validate[registerInput]
  G->>DB: INSERT users (bcrypt)
  G->>G: tokens.Issue → access JWT (15') + refresh ngẫu nhiên
  G->>DB: INSERT refresh_tokens(token_hash = sha256(refresh))
  G-->>C: 201 {user, tokens: {access_token, access_expires_at, refresh_token, refresh_expires_at, token_type}}
```

- `handlers/registrations.Store`, `handlers/logins.Store`. Sai mật khẩu trả 401 và thông báo chung "These credentials do not match our records", không tiết lộ email có tồn tại hay không.
- `tokens.Issuer.Access` ký JWT HS256 với các claim `iss` (cố định), `sub` (user id), `name`, `iat`, `exp`. `Parse` bắt buộc đúng thuật toán HS256, đúng issuer và phải có `exp`. Secret lấy từ `JWT_SECRET`, không có thì dùng `APP_KEY`.
- Các request sau gửi `Authorization: Bearer <access>`. Guard `authn.User` chỉ kiểm tra chữ ký và hạn, **không tra DB**. Nhờ vậy gateway chịu được nhiều request mà không đè lên Postgres. Đổi lại, thu hồi access token có độ trễ tối đa 15 phút.

## 2. Refresh token: xoay vòng và phát hiện dùng lại

```mermaid
sequenceDiagram
  participant C as Client
  participant G as Gateway
  participant DB as Postgres
  C->>G: POST /api/auth/refresh {refresh_token: R1}
  G->>DB: BEGIN; SELECT … WHERE token_hash = sha256(R1) FOR UPDATE
  alt R1 hợp lệ (chưa thu hồi, chưa hết hạn)
    G->>DB: UPDATE revoked_at = now (R1); INSERT R2
    G-->>C: 200 {access, refresh: R2}
  else R1 đã bị thu hồi (đã dùng trước đó)
    G->>DB: UPDATE refresh_tokens SET revoked_at = now WHERE user_id = … (mọi token)
    G->>DB: COMMIT
    G-->>C: 401 (refresh token reused)
  end
```

`tokens.Issuer.Rotate`: thu hồi toàn bộ token phải **commit** trước khi trả lỗi. Vì thế transaction trả về `outcome{reused: true}` thay vì trả error (error sẽ làm rollback mất bước thu hồi), rồi mới chuyển thành `ErrRefreshReused` sau khi commit. Đây là cơ chế phát hiện token bị đánh cắp: kẻ trộm và chủ thật không thể cùng dùng một chuỗi refresh.

## 3. Mở kết nối WebSocket

```mermaid
sequenceDiagram
  participant C as Client
  participant G as Gateway node A
  participant V as Valkey
  C->>G: GET /ws?token=<access> (Upgrade)
  G->>G: gateway.Connect: kiểm tra JWT (query hoặc header)
  G->>G: Hub.Start (1 lần/tiến trình): SUBSCRIBE gw:A, chờ xác nhận, SET node:alive:A EX 15
  G->>G: websocket.Accept (kiểm tra Origin), SetReadLimit 64 KiB
  G->>V: SADD route:u:{uid} A
  G-->>C: hello {node: A, conn_id, user_id}
  C->>G: sync {cursors}
  C->>G: (gửi lại các send chưa có ack)
```

- `handlers/gateway.Connect` → `realtime.Hub.Serve`. Trình duyệt không đặt được header khi mở WebSocket, nên token nằm ở query `?token=`. Đây là access token ngắn hạn. Cloudflare/ingress nên tắt log query string (xem [deployment-cloudflare.md](deployment-cloudflare.md)).
- **Thứ tự quan trọng:** node SUBSCRIBE kênh của mình và nhận được xác nhận *trước khi* ghi `route:u:{uid}`. Nếu làm ngược lại, fan-out có thể PUBLISH vào kênh lúc chưa có ai nghe, và frame đó mất.
- Mỗi kết nối chạy 3 goroutine: `readLoop` (goroutine của HTTP handler), `writeLoop` (gửi frame và ping mỗi 30 s), `flushLoop` (ghi receipt mỗi 1 s). Đo được ~48 KiB RAM mỗi kết nối.
- Một user có thể có nhiều kết nối (nhiều thiết bị hoặc tab). `route:u:{uid}` là một **tập** node, còn `Hub.users[uid]` là tập kết nối trên node đó.
- Node đang drain trả `503` cho kết nối mới, nên client thử node khác.

## 4. Gửi tin và server ack

```mermaid
sequenceDiagram
  participant C as Client (người gửi)
  participant G as Gateway A
  participant DB as Postgres
  C->>C: client_msg_id = UUIDv7, lưu vào pending
  C->>G: send {conversation_id, client_msg_id, body}
  G->>G: token bucket (20/s, burst 40)? không → error rate_limited
  G->>DB: BEGIN
  G->>DB: SELECT last_seq … FOR UPDATE OF c  (kiểm tra thành viên)
  G->>DB: WITH stored AS (INSERT … ON CONFLICT DO NOTHING) … advanced, announced(outbox), own
  G->>DB: COMMIT
  alt mới
    G-->>C: sent {seq, message, client_msg_id}
  else trùng (đã lưu trước đó)
    G->>DB: SELECT tin gốc
    G-->>C: sent {seq gốc, duplicate: true}
  end
  C->>C: xoá khỏi pending, append(message)
```

Code: `realtime.Conn.send` → `chat.SendMessage` → `chat.appendMessage`.

Các bước kiểm tra trong `SendMessage`:
1. `validateBody`: không rỗng sau khi cắt khoảng trắng, ≤ 4.000 byte, UTF-8 hợp lệ.
2. `uuid.Parse(client_msg_id)`. Sai thì trả `invalid_client_msg_id`.
3. Câu `SELECT … FOR UPDATE` vừa khoá vừa kiểm tra người gửi còn là thành viên. Không có dòng nào thì trả `ErrConversationNotFound` (404), không phân biệt "không tồn tại" với "không có quyền".
4. CTE ghi tin, tăng `last_seq`, ghi outbox, và đặt watermark của người gửi bằng seq mới (người gửi đương nhiên đã đọc tin của mình).

**Tình huống lỗi:**

| Tình huống | Điều xảy ra | Vì sao không mất/trùng |
|---|---|---|
| Mạng rớt trước khi server nhận frame | Client vẫn giữ tin trong `pending`, gửi lại khi có `hello` mới | Chưa lưu gì |
| Server đã commit nhưng `sent` không tới client | Client gửi lại với **cùng** `client_msg_id`. Unique constraint chặn, server trả tin gốc kèm `duplicate: true` | Seq không bị cấp lần hai |
| Lỗi DB tạm thời (`internal`) | Client tự gửi lại sau 200 ms–1 s (`retryable`) | Như trên |
| Hai thiết bị cùng gửi một lúc | Xếp hàng ở row lock, mỗi tin nhận seq liên tiếp | Seq liên tục |
| Gửi vào nhóm đã bị xoá khỏi | 404 `conversation_not_found` | — |

## 5. Outbox relay

```mermaid
sequenceDiagram
  participant R as outbox:relay (leader)
  participant DB as Postgres
  participant K as Redpanda
  loop mỗi 10 ms khi rỗng, liên tục khi có việc
    R->>DB: BEGIN; SELECT pg_try_advisory_xact_lock(7243001)
    alt không phải leader
      R->>R: ngủ 1 s (hot standby)
    else leader
      R->>DB: SELECT … FROM outbox WHERE published_at IS NULL ORDER BY id LIMIT 500
      R->>K: ProduceSync(records, key = conversation_id, acks = all)
      K-->>R: ack tất cả
      R->>DB: UPDATE outbox SET published_at = now WHERE id IN (…); COMMIT
    end
  end
```

Code: `commands.RelayOutbox.Run` → `outbox.RelayOnce(ctx, sink, 500)`. Sink là `stream.Sink(kafka)`, hoặc `commands.DirectSink` khi `FANOUT_DRIVER=direct`.

- **At-least-once:** relay crash sau khi Kafka ack nhưng trước COMMIT thì lô đó sẽ được gửi lại. Fan-out sẽ giao trùng, client bỏ qua theo seq.
- **Thứ tự:** mọi dòng outbox của một hội thoại được chèn khi đang giữ row lock của hội thoại đó, nên `id` của chúng tăng đúng theo thứ tự seq. Đọc `ORDER BY id` và produce theo lô (franz-go giữ thứ tự cho từng partition) sẽ giữ được thứ tự seq trên Kafka.
- **Chỉ một leader:** hai relay chạy song song có thể đẩy hai lô xen nhau và phá thứ tự. Advisory lock *theo transaction* tự nhả khi kết nối chết, nên standby lên thay sau tối đa ~1 s.
- `chat_outbox_lag_seconds` đo thời gian từ lúc ghi outbox tới lúc publish xong.

## 6. Fan-out tới các gateway

```mermaid
sequenceDiagram
  participant K as Redpanda partition p
  participant F as fanout:work
  participant DB as Postgres
  participant V as Valkey
  K->>F: record (conversation c, seq s)
  F->>DB: SELECT user_id FROM conversation_members WHERE conversation_id = c AND left_at IS NULL
  F->>F: recipients = members ∪ extra; ≤ 500? frame=message : frame=new_messages
  F->>V: pipeline SMEMBERS route:u:{m} cho mọi m
  F->>V: MGET node:alive:{n} cho mọi node xuất hiện
  F->>V: pipeline SREM route:u:{m} {node chết}   (dọn route cũ)
  F->>V: PUBLISH gw:{n} {users:[…], frame, created_at}  — 1 lần/node
  F->>F: offline = người không có node sống → push.Schedule (trừ người gửi)
  F->>K: MarkCommitRecords(record) (commit mỗi 1 s)
```

Code: `commands.WorkFanout` → `stream.Consume` → `fanout.Deliver` → `realtime.Publish`.

- **Consumer:** mỗi partition do một goroutine xử lý, tuần tự trong partition. `handleWithRetry` thử lại với backoff 50 ms → 5 s và *không bao giờ bỏ qua* bản ghi, trừ khi gặp `PermanentError` (JSON hỏng). Offset chỉ được mark sau khi xử lý xong. Commit chạy mỗi giây và khi partition bị thu hồi (rebalance). Crash thì phần chưa commit được xử lý lại, nghĩa là giao trùng chứ không mất.
- **Push vs pull** ([ADR-4](adr/0004-hybrid-fanout.md)): nhóm > `FANOUT_BIG_GROUP` (500) chỉ nhận `new_messages {conversation_id, seq}` (~60 byte) thay vì cả tin. Client tự sync phần thiếu. Cách này tránh 5.000 bản sao body đi qua Valkey và 5.000 lần ghi socket kích thước lớn.
- **Một PUBLISH mỗi node** thay vì mỗi user: nhóm 5.000 người trên 3 node chỉ tốn 3 lệnh PUBLISH.
- `extra` dùng cho tin hệ thống "X đã xoá Y". Y không còn là thành viên nhưng vẫn phải nhận tin này để biết mình đã bị xoá.
- `FANOUT_DRIVER=direct` bỏ Kafka: relay gọi thẳng `fanout.Deliver`. Hợp cho dev hoặc 1 node, nhưng khi đó fan-out không mở rộng ngang được.

## 7. Gateway giao tin tới socket

```mermaid
sequenceDiagram
  participant V as Valkey
  participant H as Hub (node B)
  participant W as writeLoop (mỗi conn)
  participant C as Client
  V-->>H: message trên gw:B (kênh go-redis, buffer 10.000)
  H->>H: deliverLocal: với mỗi user trong envelope, mỗi conn của user
  H->>W: enqueue (non-blocking) vào chan 256
  alt buffer đầy
    H->>C: close 1013 "slow consumer"
  end
  W->>C: ws.Write (timeout 10 s)
  W->>W: observe chat_message_delivery_latency_seconds = now − created_at
```

Code: `realtime.Hub.listen`, `Hub.deliverLocal`, `Conn.enqueue`, `Conn.writeLoop`.

`created_at` của tin được truyền theo envelope. Nhờ vậy latency đo được là **từ lúc lưu tới lúc ghi ra socket**, tính cả relay, Kafka, fan-out và Valkey.

## 8. Delivery ack và read receipt

```mermaid
sequenceDiagram
  participant B as Client B (người nhận)
  participant GB as Gateway B
  participant DB as Postgres
  participant V as Valkey
  participant A as Client A (người gửi)
  B->>GB: ack {conversation_id, seq}   (tự động sau mỗi tin được append)
  B->>GB: read {conversation_id, seq}  (khi người dùng xem)
  GB->>GB: gom vào map conv → max(seq) (Conn.recordReceipt)
  Note over GB: mỗi RECEIPT_FLUSH (1 s) hoặc khi đóng kết nối
  GB->>DB: UPDATE … SET last_read_seq/last_delivered_seq (chỉ tăng)
  alt watermark thay đổi và nhóm ≤ RECEIPT_FANOUT_LIMIT (100)
    GB->>V: Publish receipt {conversation, user, last_delivered_seq, last_read_seq} tới mọi thành viên
    V-->>A: receipt → UI hiện ✓✓ / "đã xem"
  end
```

- **Watermark** ([ADR-6](adr/0006-watermark-receipts.md)): một dòng cho mỗi (user, hội thoại) thay vì một trạng thái cho mỗi tin. "Đã đọc tới 120" đồng nghĩa với việc mọi tin ≤ 120 đã được đọc.
- **Gom lô:** B nhận 50 tin trong 1 s thì gửi 50 ack, nhưng chỉ sinh ra 1 UPDATE. Nếu cùng hội thoại có cả `read` thì bỏ qua `delivered`, vì `MarkRead` đã đẩy cả hai.
- Nhóm > 100 người không phát receipt realtime (sẽ là N² frame). Watermark vẫn được lưu, và client có thể đọc qua `GET /members`.
- REST tương đương: `PUT /api/conversations/{id}/read {seq}`.

## 9. Sync

Sync xảy ra trong 3 trường hợp: (a) sau mỗi `hello` (kết nối mới hoặc kết nối lại), (b) khi thấy seq nhảy cóc, (c) khi nhận `new_messages` của nhóm lớn.

```mermaid
sequenceDiagram
  participant C as Client
  participant G as Gateway
  participant DB as Postgres
  C->>G: sync {cursors: {"12": 40, "15": 7}, limit}
  G->>DB: hội thoại của user + last_seq, joined_seq
  loop mỗi hội thoại có last_seq > max(cursor, joined_seq)
    G->>DB: SELECT messages WHERE seq > from ORDER BY seq LIMIT n+1
    G-->>C: sync_batch {delta: {conversation_id, last_seq, messages, has_more}}
  end
  G-->>C: sync_done
  alt có delta has_more
    C->>G: sync (lại, với cursor mới)
  end
```

Code: `realtime.Conn.sync` → `chat.Sync`; phía client là `chatclient.Session.startSync/append`.

- Hội thoại không có trong `cursors` được tính từ 0. Thiết bị mới vì thế nhận toàn bộ lịch sử, chia trang 200 tin/hội thoại/vòng.
- `sync_batch` đi qua `enqueueWait`: chờ buffer có chỗ chứ không đóng kết nối, vì chính client yêu cầu khối lượng này.
- **Quy tắc append ở client** (`Session.append`), lõi của bảo đảm "đúng một lần, đúng thứ tự":
  - `seq ≤ last` → trùng, bỏ (`Duplicates++`).
  - `seq > last + 1` và không đến từ sync → thiếu tin, không hiển thị mà chạy `startSync` (`Gaps++`).
  - `seq == last + 1`, hoặc đến từ sync → append, `last = seq`, gửi `ack`.
- Mỗi thời điểm chỉ có một sync chạy. Yêu cầu sync đến trong lúc đó được gộp thành *một* vòng tiếp theo (`syncAgain`).

## 10. Gateway chết

```mermaid
sequenceDiagram
  participant C as Client (đang ở node B)
  participant B as Gateway B
  participant V as Valkey
  participant F as fanout
  participant A as Gateway A
  Note over B: SIGKILL / OOM / mất mạng
  B--xC: TCP reset
  C->>C: Disconnected; backoff full-jitter: ngẫu nhiên trong (0, min(100 ms·2^n, 5 s)]
  F->>V: SMEMBERS route:u:{c} = {B}; MGET node:alive:B = nil (TTL 15 s hết)
  F->>V: SREM route:u:{c} B   → user coi là offline → lên lịch push
  C->>A: GET /ws (endpoint kế tiếp hoặc qua load balancer)
  A->>V: SADD route:u:{c} A
  A-->>C: hello
  C->>A: sync {cursors}  → nhận các tin phát lúc mất kết nối
  C->>A: gửi lại các send chưa có sent (cùng client_msg_id)
```

- Trong tối đa 15 s (TTL của `node:alive`), fan-out vẫn PUBLISH vào `gw:B` mà không ai nghe. Các frame đó mất, nhưng **tin vẫn nằm trong DB** và client sẽ lấy lại khi sync.
- Kiểm chứng: `make chaos-gateway` SIGKILL gw-b giữa lúc tải 1.000 msg/s. Kết quả 24.708 tin, 500 lần reconnect, **0 tin mất** ([performance.md](performance.md)).

## 11. Rollout có drain

```mermaid
sequenceDiagram
  participant K as Kubernetes
  participant G as Gateway (pod cũ)
  participant C as Clients
  K->>G: xoá pod khỏi Endpoints (song song preStop sleep 3 s)
  K->>G: SIGTERM
  G->>G: Hub.Drain: draining=true; /ws mới → 503
  loop rải đều trong WS_DRAIN_WINDOW (10 s)
    G-->>C: reconnect {retry_after_ms: random(0..window)}
  end
  C->>C: đợi retry_after_ms rồi kết nối lại (tới pod khác)
  G->>G: hết window: DEL node:alive:{node}
  G->>G: Laravel đợi SERVER_SHUTDOWN_TIMEOUT cho các request còn mở
  Note over K,G: terminationGracePeriodSeconds 45 > 3 + 10 + 30
```

Code: `realtime.Hub.drainOnSignal`, `Hub.Drain`, `Conn.reconnect`; phía client xử lý `TypeReconnect` trong `Session.handle`.

Không có drain, 30.000 client của một pod sẽ cùng kết nối lại trong một giây (thundering herd) và cùng chạy sync. Rải trong 10 s cộng thêm độ trễ ngẫu nhiên phía client giữ được tải đều. PDB `maxUnavailable: 1` bảo đảm mỗi lúc chỉ một pod drain.

## 12. Client chậm (backpressure)

- Mỗi kết nối có buffer 256 frame (`WS_SEND_BUFFER`). `enqueue` không bao giờ chặn: buffer đầy thì đóng kết nối với mã **1013 Try Again Later** (`slow_consumer`) ([ADR-8](adr/0008-backpressure.md)).
- Vì sao đóng mà không chờ: một client 3G yếu không được phép làm `deliverLocal` (goroutine phục vụ *mọi* user của node) đứng lại. Thêm vào đó, buffer không giới hạn thì sớm muộn gateway hết RAM.
- Client bị đóng sẽ reconnect và sync. Tin không mất, chỉ đến chậm hơn.
- Metric: `chat_ws_disconnects_total{reason="slow_consumer"}`. Có cảnh báo `ChatSlowConsumerDisconnects`.

## 13. Push notification

```mermaid
sequenceDiagram
  participant F as fanout
  participant V as Valkey
  participant Q as queue:work
  participant DB as Postgres
  F->>V: SET push:pending:{u}:{c} 1 NX EX (delay + 60 s)
  alt mới set (chưa có lịch)
    F->>V: queue.Delay(5 s).Dispatch(NotifyOffline{u, c})
  else đã có lịch
    F->>F: bỏ qua (gộp vào thông báo sắp gửi)
  end
  Note over Q: 5 s sau
  Q->>V: DEL push:pending:{u}:{c}
  Q->>V: PresenceOf(u): còn route sống?
  alt online lại rồi
    Q->>Q: bỏ (đã nhận qua socket)
  else vẫn offline
    Q->>DB: unread = last_seq − max(last_read_seq, joined_seq); tin cuối
    Q->>DB: INSERT push_notifications ("N tin nhắn mới" / body tin cuối)
    Q->>Q: log "push sent (mock FCM)"
  end
```

Code: `push.Schedule`, `push.NotifyOffline.Handle`, `push.Notify`. Một loạt 50 tin trong 5 s chỉ tạo **một** thông báo "50 new messages". Người gửi không bao giờ nhận push cho tin của chính mình.

## 14. Nhóm

| Thao tác | Endpoint | Hàm | Quyền | Tin hệ thống |
|---|---|---|---|---|
| Tạo 1–1 | `POST /api/conversations {kind:"direct", user_id}` | `chat.CreateDirect` | ai cũng được | — |
| Tạo nhóm | `POST /api/conversations {kind:"group", title, member_ids}` | `chat.CreateGroup` | người tạo thành admin | `Ada created the group "Team"` |
| Thêm người | `POST …/members {user_ids}` | `chat.AddMembers` | admin | "Ada added Bob, Cy" |
| Xoá người | `DELETE …/members/{user}` | `chat.RemoveMember` | admin | "Ada removed Bob" (+ `extra=[Bob]`) |
| Rời nhóm | `DELETE …/members/{me}` | `chat.RemoveMember` | bản thân | "Bob left" |

Mọi thao tác thay đổi thành viên đều khoá dòng hội thoại (`lockGroupAsAdmin`), nên chúng xếp hàng cùng với tin nhắn. Tin hệ thống cũng nhận một seq. Hệ quả: thứ tự "được thêm vào" so với các tin xung quanh là xác định. Người mới có `joined_seq = last_seq` tại thời điểm được thêm, và sẽ thấy tin hệ thống thông báo mình được thêm cùng mọi tin sau đó.

`fanout` dùng `Hub.Members` (cache 5 s) cho typing và receipt, nhưng dùng truy vấn DB trực tiếp cho tin nhắn. Danh sách người nhận tin vì thế luôn chính xác ngay sau khi thêm hoặc xoá thành viên.

## 15. Presence và typing

- **Online** = `route:u:{uid}` có ít nhất một node đang sống (`node:alive:{node}` còn TTL). **Last seen** = `lastseen:u:{uid}`, ghi khi kết nối cuối cùng của user đóng. API: `GET /api/users/{id}/presence` → `{user_id, online, last_seen}`.
- Heartbeat: tick `gateway-heartbeat` của Laravel (`laravel.Tick`, mỗi 5 s, jitter 1 s, chỉ chạy trên tiến trình server) làm mới `node:alive` với TTL 15 s. Tick `gateway-repair-routes` (30 s) ghi lại toàn bộ route cục bộ, phòng trường hợp Valkey khởi động lại và mất dữ liệu.
- **Typing** là best-effort: không lưu, không đi qua outbox hay Kafka. Gateway publish thẳng tới các thành viên khác (nhóm ≤ 100) và trừ vào token bucket gửi tin.

## 16. Gửi tin qua HTTP

`POST /api/conversations/{id}/messages {client_msg_id, body}` gọi cùng `chat.SendMessage`. Kết quả: **201** khi tạo mới, **200** khi trùng (trả tin gốc). Dùng cho client không giữ WebSocket (bot, webhook) hoặc làm đường dự phòng. Fan-out diễn ra y hệt vì đi qua outbox. Rate limit 600/phút/user.
