# Logic code

Tài liệu này dẫn đường trong code: package nào làm gì, hàm nào là điểm vào, và **bất biến** (invariant) nào code phải giữ. Khi sửa code, hãy kiểm tra lại các bất biến ghi ở cuối mỗi mục.

## Cấu trúc thư mục

```
main.go                  laravel.Run(bootstrap.Options())
bootstrap/app.go         Options: routes, middleware (TrustedProxies), services, ticks (heartbeat…), commands, jobs
routes/                  api.go (REST), web.go (Bare: /ws), channels.go (trống)
handlers/<resource>/     handler mỏng, mỗi resource một package: Index/Store/Show/Update/Destroy
authn/                   guard JWT (authn.User), middleware ThrottleAuth
tokens/                  JWT access + refresh token xoay vòng
chat/                    LÕI NGHIỆP VỤ: gửi tin, seq, sync, hội thoại, thành viên, watermark, lỗi
realtime/                WebSocket gateway: frames, Hub (mỗi node), Conn (mỗi socket), router Valkey
outbox/                  relay outbox → sink (leader bằng advisory lock)
stream/                  Kafka/Redpanda: producer, consumer at-least-once
fanout/                  Deliver: chọn người nhận, push vs pull, Publish, lên lịch push
push/                    push notification: gộp bằng SETNX, job trễ, Notify (mock FCM)
metrics/                 Prometheus collectors + listener riêng (METRICS_ADDR)
services/                Services{Tokens, Hub, Fanout, Stream, …} dựng từ env
commands/                outbox:relay, outbox:prune, fanout:work, kafka:topic, schedule
jobs/                    danh sách job (push.NotifyOffline)
models/                  User, Conversation, ConversationMember, Message, PushNotification
database/migrations/     schema (SQL thuần cho bảng chat)
chatclient/              thư viện client Go: API REST + Session WebSocket tự phục hồi
cmd/chatcli/             CLI chat tương tác
cmd/loadtest/            load test / chaos test (connections, throughput, chaos, biggroup)
tests/feature/           test HTTP qua laraveltest (DB thật, rollback mỗi test)
tests/e2e/               test end-to-end với stack thật (build tag e2e)
scripts/devstack.sh      chạy 2 gateway + relay + fanout + worker trên máy local
deploy/                  k8s (kustomize), argocd, prometheus/grafana/tempo
```

## Laravel for Go dùng những gì

| Tính năng framework | Dùng ở đâu | Ghi chú |
|---|---|---|
| `laravel.Options`, `routes.API/Web/Bare` | `bootstrap/app.go`, `routes/` | `Bare` cho `/ws`: không session/CSRF, `.Timeout(0)` vì kết nối sống lâu |
| `web.Request`: `r.Validate[T]`, `r.Query[T]`, `r.Bind[T]`, `r.PathInt`, `r.User[T]` | `handlers/*` | Struct input có `Rules()` dùng `validation.For` |
| `auth.Via(guard)` | `authn.Required` | Guard stateless: đọc Bearer JWT, không có session |
| `middleware.ThrottlePerMinute(n).WithBucket` | auth, `POST messages` | Bucket lưu trong cache Redis, dùng chung giữa các node |
| `db.Select/SelectOne/Exec`, `db.TransactionValue(WithAttempts)`, `db.In`, `db.IsNotFound` | `chat`, `tokens`, `outbox`, `push` | Placeholder `?`. Transaction gắn vào `ctx`, nên mọi lệnh `db.*` dùng ctx đó đều chạy trong transaction |
| `redis.From(ctx)` | `realtime`, `push`, `fanout` | Client go-redis `UniversalClient` |
| `queue.Delay(d).Dispatch(job)`, `jobs.All` | `push` | Worker `queue:work` |
| Console command (`Name/Description/Flags/Run/LongRunning`) | `commands/` | ctx bị huỷ khi nhận SIGTERM |
| `laravel.Tick{Every, Immediately, When}` | `bootstrap/app.go` | Heartbeat 5 s, repair route 30 s, listener metrics. Chỉ chạy trên `host.IsServer()` |
| `schedule.Schedule` | `commands/schedule.go` | `outbox:prune` mỗi giờ |
| `laravel.BuildServices`, `services.From(ctx)` | `services/` | Một `*Services` cho mỗi tiến trình |
| `date.Now(ctx)` | khắp nơi | Test có thể đóng băng thời gian |
| `laraveltest` (`tests.New`, `ActingAs`, `WithToken`, `PostJSON`, `AssertJSONPath`, `RefreshDatabase`) | `tests/feature` | |
| `m.Proxies` | `bootstrap/app.go` | Lấy từ `TRUSTED_PROXIES`, để throttle nhìn thấy IP thật của client |

Phần **không** dùng: Reverb/broadcasting (`BROADCAST_CONNECTION=discard`), Inertia/frontend, session cookie cho API.

---

## `chat`: lõi nghiệp vụ

### `SendMessage(ctx, Send) (Sent, error)` (`chat/messages.go`)
1. Kiểm tra body và UUID.
2. Mở `db.TransactionValueWithAttempts(ctx, 3, …)`.
3. `SELECT c.last_seq … JOIN conversation_members … FOR UPDATE OF c`: vừa khoá vừa kiểm tra quyền.
4. `appendMessage(ctx, lastSeq+1, newMessage{…})` chạy một câu CTE (`appendStatement`) và trả về `stored`.
5. `stored == false` nghĩa là trùng. Khi đó `SELECT` tin gốc theo `(conversation_id, sender_id, client_msg_id)` và trả về với `Duplicate: true`.

`appendMessage` dựng `models.Message` và `Event` JSON **trong Go** trước khi ghi. Lý do: payload outbox cần đúng seq và created_at của tin, mà không muốn tốn thêm một round-trip `RETURNING` rồi `INSERT outbox`. `now` được cắt tới micro giây để khớp `timestamptz`.

**Bất biến:**
- Chỉ `appendMessage` được INSERT vào `messages`, và chỉ khi đang giữ khoá dòng `conversations` (người gọi phải `FOR UPDATE` trước). Vi phạm điều này thì seq có thể trùng hoặc có lỗ hổng.
- Insert tin, tăng `last_seq` và ghi outbox luôn nằm trong cùng một transaction. Tách ra thì sẽ có tin không bao giờ được fan-out, hoặc fan-out một tin không tồn tại.
- Tin trùng không được tiêu tốn seq.

### `Sync`, `MessagesAfter`, `MessagesBefore`
Đọc theo PK `(conversation_id, seq)`. `from = max(cursor, joined_seq)` để thành viên mới không thấy lịch sử cũ. Lấy `limit + 1` dòng để biết `has_more`.

### Hội thoại và thành viên (`chat/conversations.go`)
- `CreateDirect`: kiểm tra không tự chat với chính mình và người kia tồn tại, `INSERT … ON CONFLICT (direct_key) DO NOTHING`, rồi `SELECT` theo `direct_key` và thêm 2 thành viên.
- `CreateGroup`: tạo hội thoại, thêm người tạo làm admin, thêm các thành viên khác (`uniqueWithout`), cập nhật `member_count`, ghi tin hệ thống "created the group".
- `AddMembers`: `lockGroupAsAdmin` (khoá dòng, kiểm tra là nhóm và người gọi là admin), `usersExist`, `upsertMember` (thêm mới hoặc gia nhập lại, đặt `joined_seq = last_seq`), kiểm tra `MaxGroupMembers`, ghi tin hệ thống.
- `RemoveMember`: admin xoá người khác, hoặc tự rời nhóm. Đặt `left_at`, ghi tin hệ thống với `extra=[removed]` để người bị xoá cũng nhận được.
- `ListConversations` / `ShowConversation` dùng `summaryQuery`, tính `unread_count = last_seq − max(last_read_seq, joined_seq)`.

**Bất biến:** mọi thay đổi thành viên khoá dòng hội thoại, nên xếp hàng cùng với tin nhắn. `member_count` luôn bằng số dòng có `left_at IS NULL`.

### Watermark (`chat/receipts.go`)
`MarkDelivered` / `MarkRead` → `mark()`: `UPDATE … WHERE watermark < least(seq, last_seq) RETURNING`. Không có dòng nào được cập nhật nghĩa là `changed=false`. Khi đó vẫn đọc giá trị hiện tại để trả về, và cũng là để kiểm tra người gọi còn là thành viên.

**Bất biến:** watermark chỉ tăng và luôn ≤ `last_seq`. `last_read_seq ≤ last_delivered_seq`.

### Lỗi (`chat/errors.go`)
`*chat.Error{Status, Code, Message}`. Laravel đọc `StatusCode()` để trả HTTP status. Gateway lấy `Code` để điền vào frame `error` (`realtime.describe`). Lỗi không phải `*chat.Error` thì thành `internal` và được ghi log.

---

## `realtime`: gateway

### Các kiểu dữ liệu chính
- `Hub` (một cho mỗi tiến trình, nằm trong `Services`): `users map[userID]map[*Conn]struct{}` bảo vệ bằng `sync.RWMutex`, cùng `count`, `draining`, `rdb`, `memberCache`.
- `Conn` (một cho mỗi socket): `out chan outbound` (buffer `WS_SEND_BUFFER`), `limiter *rate.Limiter`, `delivered/read map[conv]seq` (receipt đang chờ ghi), `closed chan`.
- `Envelope{Users []int64, Frame json.RawMessage, CreatedAt}`: thứ đi qua Valkey pub/sub. Frame được encode **một lần** ở fan-out, gateway chuyển nguyên byte xuống mọi socket mà không encode lại.

### Vòng đời (`realtime/conn.go`, `realtime/hub.go`)
```
Hub.Serve
 ├─ draining? → 503
 ├─ Hub.Start (sync.Once): Subscribe gw:{node} + Receive (xác nhận) → Heartbeat → go listen → go drainOnSignal
 ├─ websocket.Accept (OriginPatterns, compression tuỳ chọn)
 ├─ Hub.register: users[uid][c]; SADD route:u:{uid} node
 ├─ go writeLoop  (out → ws.Write; ping 30 s; lỗi → cancel)
 ├─ go flushLoop  (mỗi RECEIPT_FLUSH → flushReceipts)
 ├─ enqueue hello
 ├─ readLoop → handle(frame) theo type
 └─ (kết thúc) close → flushReceipts lần cuối → unregister (SREM + lastseen nếu là conn cuối của user)
```

### Các quyết định trong code
- **`enqueue` không chặn** (`select { case c.out <- m: default: close(1013) }`). Hàm này được gọi từ `deliverLocal`, goroutine duy nhất đọc pub/sub của cả node. Nếu chặn ở đây, một client chậm sẽ làm đứng cả node.
- **`enqueueWait`** chỉ dùng cho sync: client chủ động xin nên được phép chờ. Hàm chạy trên goroutine `readLoop` của chính kết nối đó, nên không ảnh hưởng người khác.
- **`close` chạy `ws.Close` trong goroutine riêng.** `Close` chờ handshake đóng tối đa 5 s và không được làm `deliverLocal` đứng lại.
- **`unregister` có chốt chống race:** sau khi `SREM`, nếu trong lúc đó user lại có kết nối mới trên node này thì `SADD` lại.
- **`Members` có cache 5 s** cho typing và receipt (rất nhiều, chịu được dữ liệu cũ). Tin nhắn thì luôn đọc thành viên trực tiếp từ DB ở fan-out.
- **`Drain`**: `CompareAndSwap` để chỉ chạy một lần. Mỗi kết nối được gửi `reconnect` vào một thời điểm rải đều trong cửa sổ drain, với `retry_after_ms` ngẫu nhiên. Hết cửa sổ thì `DEL node:alive`.

### Router (`realtime/router.go`)
`Publish(ctx, rdb, userIDs, frame, createdAt) (offline []int64, err)`:
1. Pipeline `SMEMBERS route:u:{id}` cho mọi user (chia lô 1.000).
2. Gom theo node, rồi `MGET node:alive:{n}` cho các node xuất hiện.
3. Route trỏ tới node chết thì `SREM` (dọn dẹp lười).
4. Mỗi node sống nhận **một** lệnh `PUBLISH gw:{n}` với danh sách user của nó.
5. Trả về các user không có node sống nào (offline).

**Bất biến:** một node phải SUBSCRIBE kênh của mình xong rồi mới ghi route, và chỉ được coi là sống khi `node:alive` còn TTL.

---

## `outbox` và `stream`

- `outbox.RelayOnce`: trong một transaction gồm advisory lock, SELECT 500 dòng, `sink(rows)`, rồi đánh dấu published. Sink lỗi thì rollback, và lô đó sẽ được thử lại ở vòng sau.
- `stream.NewProducer`: `RequiredAcks(AllISRAcks)`, linger 1 ms, nén lz4. Idempotent producer bật mặc định trong franz-go.
- `stream.Consume`: `AutoCommitMarks` (chỉ commit offset đã mark), commit mỗi 1 s, commit cả khi partition bị thu hồi. Mỗi partition một goroutine. `handleWithRetry` không bao giờ bỏ qua bản ghi, trừ `PermanentError`.
- `stream.shutdown`: commit lần cuối, `LeaveGroupContext` và `Close`, tất cả trong tối đa 5 s. Lý do: `Close()` của franz-go tự `LeaveGroup` mà không có deadline, và có thể treo mãi nếu đúng lúc đang rebalance. Lỗi này đã gặp khi phát triển: tiến trình bỏ qua SIGTERM và group kẹt ở trạng thái `PreparingRebalance`.

## `fanout`, `push`

- `fanout.Deliver`: chi tiết ở [flows.md §6](flows.md#6-fan-out-tới-các-gateway). Chạy hai lần cho cùng một sự kiện vẫn an toàn.
- `push.Schedule`: dùng `SETNX` để gộp nhiều tin thành một thông báo. `NotifyOffline.Handle` xoá key, kiểm tra presence, rồi gọi `Notify`. `Notify` ghi `push_notifications` và log (mock).

## `tokens`, `authn`

- `tokens.Issuer`: `Access` / `Parse` (HS256, bắt buộc issuer và exp), `Issue` (refresh 32 byte ngẫu nhiên, lưu SHA-256), `Rotate` (khoá dòng, phát hiện dùng lại).
- `authn.User`: guard lấy Bearer token, `Parse`, trả `models.User{ID, Name}` mà không tra DB. `authn.ThrottleAuth` đọc giới hạn từ `Services`.

## `chatclient`: client tham chiếu

- `Client`: các lời gọi REST. `Endpoints` là danh sách gateway dự phòng (thay cho load balancer khi chạy local).
- `Session` (`Open`): một goroutine `run` lo vòng dial → serve → backoff. Mọi thay đổi trạng thái hội thoại (`last`) đi qua `append`. Các sự kiện được đẩy ra kênh `Events()`.
- Test thuộc tính (`session_test.go`, `testing/quick`, 500 ca): với mọi luồng frame có trùng, đảo thứ tự hoặc mất mát, kèm sync bù, kết quả hiển thị luôn **đúng thứ tự và đúng một lần**.

## `cmd/loadtest`

| Scenario | Đo gì | Cách đo |
|---|---|---|
| `connections` | RAM và goroutine trên mỗi kết nối | Đọc `process_resident_memory_bytes` và `go_goroutines` trước và sau khi mở N kết nối |
| `throughput` | msg/s đã lưu, latency từ lúc lưu tới lúc người nhận nhận được | N/2 cặp DM, mỗi người gửi `rate` msg/s. Mỗi tin mang thời điểm gửi. Đếm tin mất |
| `chaos` | 0 tin mất khi kill gateway | Như throughput, chạy `-kill-cmd` sau `-kill-after`. Cuối cùng đối chiếu mọi tin đã nhận `sent` với những gì người nhận có |
| `biggroup` | Thời gian tới tất cả thành viên online | Tạo nhóm N người, gửi 1 tin, đo thời điểm từng người nhận |
