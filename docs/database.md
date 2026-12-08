# Database

PostgreSQL 18. Mọi bảng được tạo bằng **migration của Laravel for Go**, được biên dịch sẵn vào binary:

- `database/migrations/0001_01_01_000000_create_users_table.go` và các migration skeleton khác (users, sessions, cache, jobs)
- `database/migrations/2026_12_08_000001_create_chat_tables.go` cho các bảng chat, viết bằng SQL thuần qua `db.Exec` vì cần `PARTITION BY HASH`

Chạy: `./app migrate --force`. Migration chỉ đi tiến (forward-only), không có `down`. Muốn thay đổi thì viết migration mới.

## 1. Sơ đồ quan hệ

```mermaid
erDiagram
  users ||--o{ conversation_members : "là thành viên"
  users ||--o{ refresh_tokens : "có"
  users ||--o{ push_notifications : "nhận"
  conversations ||--o{ conversation_members : "có"
  conversations ||--o{ messages : "chứa (không FK, partition)"
  conversations ||--o{ push_notifications : ""
  outbox }o..|| messages : "sự kiện message.created"

  users { bigint id PK
    string name
    string email UK
    string password }
  conversations { bigint id PK
    varchar kind "direct | group"
    varchar title
    varchar direct_key UK "min:max với direct"
    bigint last_seq "seq cấp gần nhất"
    int member_count
    bigint created_by FK }
  conversation_members { bigint conversation_id PK
    bigint user_id PK
    varchar role "member | admin"
    bigint joined_seq "chỉ thấy tin có seq > joined_seq"
    bigint last_delivered_seq "watermark đã nhận"
    bigint last_read_seq "watermark đã đọc"
    timestamptz left_at "NULL = đang là thành viên" }
  messages { bigint conversation_id PK
    bigint seq PK
    bigint sender_id "NULL = tin hệ thống"
    uuid client_msg_id
    varchar kind "text | system"
    text body
    timestamptz created_at }
  outbox { bigserial id PK
    varchar topic
    varchar key "conversation_id"
    jsonb payload
    timestamptz published_at "NULL = chưa relay" }
```

## 2. Từng bảng

### `conversations`
Mỗi dòng là một hội thoại. **`last_seq` là bộ đếm seq** của hội thoại. Dòng này đóng vai *mutex* cho mọi người gửi vào cùng hội thoại: `SELECT … FOR UPDATE` khoá dòng, cộng 1, ghi tin, rồi commit.

- `direct_key` có dạng `"{min(uid)}:{max(uid)}"` và là UNIQUE. Hai người chỉ có đúng một hội thoại 1–1, kể cả khi cả hai cùng bấm "nhắn tin" một lúc (`INSERT … ON CONFLICT (direct_key) DO NOTHING`, sau đó `SELECT`).
- `member_count` là bản sao số thành viên đang hoạt động, dùng để kiểm tra giới hạn nhóm (≤ 10.000) mà không phải `count(*)`.
- `updated_at` được đẩy lên mỗi khi có tin mới. `Sync` và danh sách hội thoại sắp xếp theo cột này.

### `conversation_members`
PK `(conversation_id, user_id)`. Có index phụ `(user_id) WHERE left_at IS NULL` để trả lời nhanh câu hỏi "user này đang ở những hội thoại nào".

| Cột | Ý nghĩa |
|---|---|
| `role` | `admin` được thêm/xoá người. Người tạo nhóm là admin |
| `joined_seq` | Seq của hội thoại tại lúc vào nhóm. Thành viên mới **không** thấy lịch sử trước đó: mọi truy vấn dùng `seq > max(cursor, joined_seq)` |
| `last_delivered_seq` | Watermark "đã nhận tới seq N" ([ADR-6](adr/0006-watermark-receipts.md)). Chỉ tăng, không vượt `last_seq` |
| `last_read_seq` | Watermark "đã đọc tới seq N". Đọc thì cũng coi là đã nhận |
| `left_at` | Rời nhóm hoặc bị xoá. Dòng được giữ lại để lịch sử còn nguyên. Vào lại thì `left_at = NULL` và `joined_seq` mới |

Số tin chưa đọc = `last_seq − max(last_read_seq, joined_seq)`. Không có bảng trạng thái cho từng tin.

### `messages` (partition theo hash)

```sql
create table messages (
  conversation_id bigint not null,
  seq bigint not null,
  sender_id bigint,
  client_msg_id uuid,
  kind varchar(16) not null default 'text',
  body text not null,
  created_at timestamptz not null default now(),
  primary key (conversation_id, seq),
  unique (conversation_id, sender_id, client_msg_id)
) partition by hash (conversation_id);
-- messages_p00 … messages_p15: for values with (modulus 16, remainder i)
```

- **PK `(conversation_id, seq)`** vừa là ràng buộc duy nhất vừa là index cho mọi truy vấn đọc (`seq > ? ORDER BY seq LIMIT ?`, `seq < ? ORDER BY seq DESC`).
- **UNIQUE `(conversation_id, sender_id, client_msg_id)`** dùng để chống trùng. Khoá partition (`conversation_id`) phải nằm trong mọi unique index của bảng partition, và nó có ở đây. Tin hệ thống có `sender_id`/`client_msg_id` NULL, mà NULL không xung đột với nhau.
- **Không có FK sang `conversations`.** FK từ bảng partition làm mỗi insert phải khoá `FOR KEY SHARE` dòng cha. Dòng cha đã bị khoá `FOR UPDATE` trong cùng transaction thì không sao, nhưng FK vẫn tốn thêm một lần kiểm tra trên đường nóng. Tính toàn vẹn được bảo đảm vì chỉ `chat.appendMessage` ghi vào bảng này, và luôn ghi dưới khoá dòng cha.
- **16 partition** chia tải autovacuum và index ra 16 cây B-tree nhỏ hơn. Số partition là hằng `messagePartitions`. Muốn đổi thì phải tạo bảng mới và chép dữ liệu (xem §6).
- `client_msg_id` kiểu `uuid` (16 byte). Client nên dùng UUIDv7 (`uuid.NewV7()`, sắp theo thời gian) để index ít bị phân mảnh.

### `outbox`

```sql
create table outbox (id bigserial primary key, topic varchar(64), key varchar(64),
  payload jsonb, created_at timestamptz, published_at timestamptz);
create index outbox_unpublished_index on outbox (id) where published_at is null;
```

Sự kiện `message.created` được ghi **trong cùng transaction** với tin nhắn (transactional outbox, [ADR-1](adr/0001-delivery-guarantees.md)). Partial index chỉ chứa các dòng chưa publish, nên luôn nhỏ dù bảng có lớn. Relay đọc `WHERE published_at IS NULL ORDER BY id LIMIT 500`. `outbox:prune` chạy mỗi giờ, xoá những dòng đã publish quá 1 giờ.

Payload (JSON) có dạng `{"type":"message.created","message":{…models.Message…},"extra":[user ids]}`. `extra` chứa những người cần nhận tin nhưng không còn là thành viên, ví dụ người vừa bị xoá cần nhận tin hệ thống "X đã xoá Y".

### `refresh_tokens`
`token_hash char(64)` là SHA-256 (hex) của token, UNIQUE. Token gốc không bao giờ được lưu. Các cột `expires_at` và `revoked_at` cho biết token còn dùng được không. Logic xoay vòng nằm ở `tokens.Rotate` (xem [flows.md § Refresh](flows.md#2-refresh-token-xoay-vòng-và-phát-hiện-dùng-lại)).

### `push_notifications`
Ghi lại mỗi push notification đã gửi (đây là bản mock FCM/APNs): `unread_count`, `up_to_seq`, `title`, `body`. API `GET /api/notifications` đọc bảng này.

### Bảng của framework
`users`, `sessions`, `cache`, `jobs`/`failed_jobs` lấy từ skeleton của Laravel for Go. Queue thật chạy trên Redis (`QUEUE_CONNECTION=redis`), bảng `jobs` không được dùng.

## 3. Các câu SQL trên đường nóng

### Gửi tin: 4 round-trip, gồm BEGIN và COMMIT

```sql
BEGIN;
-- (1) khoá hội thoại + kiểm tra người gửi là thành viên, trong 1 câu
SELECT c.last_seq FROM conversations c
JOIN conversation_members m ON m.conversation_id = c.id AND m.user_id = $sender AND m.left_at IS NULL
WHERE c.id = $conv FOR UPDATE OF c;

-- (2) mọi thứ còn lại trong 1 câu CTE (chat.appendStatement)
WITH stored AS (
  INSERT INTO messages (...) VALUES ($conv, $last_seq + 1, ...)
  ON CONFLICT (conversation_id, sender_id, client_msg_id) DO NOTHING
  RETURNING conversation_id, seq
), advanced AS (
  UPDATE conversations SET last_seq = stored.seq, updated_at = $now FROM stored WHERE id = stored.conversation_id
), announced AS (
  INSERT INTO outbox (topic, key, payload, created_at) SELECT 'chat.messages', $conv, $payload, $now FROM stored
), own AS (
  UPDATE conversation_members SET last_delivered_seq = stored.seq, last_read_seq = stored.seq, updated_at = $now
  FROM stored WHERE conversation_id = stored.conversation_id AND user_id = $sender
)
SELECT count(*) FROM stored;            -- 1 = đã lưu, 0 = trùng
COMMIT;
```

Vì sao đúng:
- Mọi người gửi vào cùng hội thoại phải xếp hàng ở (1). Người đang giữ khoá đọc được `last_seq` mới nhất, nên `seq = last_seq + 1` không bao giờ trùng và không có lỗ hổng.
- Trùng `client_msg_id` thì `stored` rỗng, nên `advanced`/`announced`/`own` không làm gì. **Seq không bị đốt**, hội thoại không đổi. Code chạy thêm một `SELECT` để trả về tin gốc.
- Payload outbox (gồm seq và created_at) được dựng sẵn trong Go với `now` cắt tới micro giây, khớp độ chính xác của `timestamptz`. Nhờ vậy sự kiện gửi đi giống hệt dòng đã lưu.

### Sync / phân trang

```sql
-- hội thoại của user + last_seq (index conversation_members_user_id_index)
SELECT m.conversation_id, c.last_seq, m.joined_seq FROM conversation_members m
JOIN conversations c ON c.id = m.conversation_id
WHERE m.user_id = $u AND m.left_at IS NULL ORDER BY c.updated_at DESC;
-- với mỗi hội thoại có last_seq > cursor: (PK, đúng 1 partition)
SELECT … FROM messages WHERE conversation_id = $c AND seq > $from ORDER BY seq LIMIT $n + 1;
```

Lấy thêm một dòng (`LIMIT n+1`) để biết `has_more` mà không phải đếm.

### Watermark

```sql
UPDATE conversation_members m SET last_read_seq = least($seq, c.last_seq),
       last_delivered_seq = greatest(m.last_delivered_seq, least($seq, c.last_seq))
FROM conversations c
WHERE c.id = m.conversation_id AND m.conversation_id = $c AND m.user_id = $u AND m.left_at IS NULL
  AND m.last_read_seq < least($seq, c.last_seq)
RETURNING …;
```

Điều kiện `<` khiến watermark chỉ tăng. Một ack cũ đến muộn sẽ không làm gì (0 dòng), nên cũng không phát receipt thừa.

## 4. Khoá và tranh chấp

| Khoá | Ai giữ | Bao lâu | Hệ quả |
|---|---|---|---|
| Row lock `conversations[id]` | `SendMessage`, `appendSystemMessage`, `lockGroupAsAdmin` | Một transaction (~1–3 ms) | Mọi tin của **cùng một hội thoại** được ghi tuần tự. Hội thoại khác nhau chạy song song hoàn toàn. Nhóm rất đông có nhiều người cùng gõ sẽ bị giới hạn bởi độ dài transaction, xem [ADR-2](adr/0002-per-conversation-seq.md) |
| Row lock `conversation_members[c,u]` | Watermark update | Một câu lệnh | Không đáng kể |
| Advisory lock `7243001` (xact) | `outbox:relay` | Một lô relay | Chỉ một relay làm leader. Bản còn lại thấy `pg_try_advisory_xact_lock = false` và chờ 1 s |

`db.TransactionValueWithAttempts(ctx, 3, …)` của Laravel for Go tự chạy lại transaction khi gặp lỗi serialization hoặc deadlock.

## 5. Connection pool

- `DB_MAX_CONNECTIONS` (mặc định 10) là kích thước pool pgx **cho mỗi tiến trình**. Gateway nên đặt 40.
- Tổng kết nối tới Postgres ≈ `gateway × 40 + relay × 10 + fanout × 10 + worker × 10`. Với 3 gateway thì khoảng 160. `max_connections` của Postgres phải lớn hơn mức này (compose đặt 300, manifest k3s đặt 400).
- Với cluster lớn hãy đặt PgBouncer ở chế độ `transaction` phía trước. Code không dùng prepared statement có tên kéo dài qua nhiều transaction, cũng không dùng `LISTEN` hay biến session.

## 6. Kích thước, giữ dữ liệu, mở rộng

- Một tin trung bình (~100 byte body) chiếm khoảng 250 byte trên heap và index. 20k msg/s liên tục tạo ~430 GB/ngày. Với tải như vậy, Postgres đơn không còn là lựa chọn lâu dài.
- **Tiêu chí chuyển sang ScyllaDB/Cassandra** ([ADR-7](adr/0007-storage-postgres-hash-partitions.md)): một trong các điều sau xảy ra kéo dài: (a) WAL vượt khả năng ghi của một primary (> ~150 MB/s), (b) bảng `messages` > 5 TB, (c) p99 commit > 20 ms dù đã tinh chỉnh. Khi đó `messages` chuyển sang bảng wide-row `(conversation_id, bucket) → seq`. `conversations` và `members` vẫn ở Postgres.
- **Đổi số partition:** tạo `messages_new` với modulus mới, dual-write bằng trigger, chép dữ liệu nền theo khoảng `conversation_id`, rồi đổi tên trong một transaction ngắn.
- **Giữ dữ liệu:** chưa có TTL. Muốn xoá tin cũ thì nên chuyển sang partition kép (hash theo hội thoại, range theo tháng) để `DROP` cả partition thay vì `DELETE`.

## 7. Backup và khôi phục

- k3s/homelab: `pg_dump -Fc` theo CronJob, hoặc dùng operator **CloudNativePG** có backup liên tục (WAL archiving) lên S3/R2.
- Production: Postgres managed có PITR.
- Sau khi khôi phục từ một thời điểm cũ, một số tin client đã thấy có thể không còn, và seq sẽ được cấp lại. Client đang giữ `last_seq` lớn hơn thực tế sẽ thấy hội thoại "đứng im" cho tới khi vượt mốc đó. Quy trình xử lý nằm trong runbook [database.md](runbooks/database.md).
