# Hiệu năng: kết quả đo

> Mọi con số dưới đây đều được **đo thật** bằng `cmd/loadtest`, ngày 2026-12-08, trên **một laptop dùng chung**: 12 core, Linux 6.8. Postgres, Valkey, Redpanda (Docker), 2 gateway, relay, fanout, worker và cả trình tạo tải đều chạy trên cùng máy, song song với các ứng dụng khác (load average 7–10 trước khi đo). Vì vậy đây là **mức sàn**, không phải năng lực của cluster. Chỗ nào chưa đạt mục tiêu ROADMAP, bảng ghi rõ là chưa đạt.

## Measured

| Hạng mục | Mục tiêu (ROADMAP) | Đo được | Đạt? | Lệnh |
|---|---|---|---|---|
| RAM mỗi kết nối WebSocket | nhỏ để 100k / 3 node | **~48 KiB RSS**, 3 goroutine mỗi kết nối (10.000 kết nối: +471 MiB) | ✅ suy ra: 100k kết nối ≈ 4,7 GiB, tức ~1,6 GiB cho mỗi node khi chia 3 | `make loadtest-connections USERS=10000` |
| Thời gian mở kết nối | — | 10.000 kết nối trong 3,2 s (concurrency 200) | — | như trên |
| Latency từ lúc lưu tới người nhận, 1.000 msg/s | p99 < 100 ms | **p50 42 ms · p95 76 ms · p99 95–99 ms** (29.801 tin, 0 mất) | ✅ (sát ngưỡng trên máy dùng chung). Một lần đo khi máy rảnh hơn: p50 9 ms, p99 46 ms | `make loadtest-throughput USERS=400 RATE=5` |
| Throughput bền vững | ≥ 20k msg/s | **~2.200 msg/s** khi bão hoà (mục tiêu 5k, 2.000 người dùng). Latency p99 951 ms | ❌ trên máy đơn. Phân tích điểm nghẽn ở §3 | `make loadtest-throughput USERS=2000 RATE=5` |
| Kill gateway giữa lúc tải | 0 tin mất | **0 mất** / 24.708 tin. SIGKILL gw-b ở giây 12, 500 client reconnect, p99 394 ms, max 1,63 s trong lúc chuyển node | ✅ | `make chaos-gateway` |
| Nhóm 2.000 người | — | p50 317 ms · p99 424 ms | ✅ | `make loadtest-biggroup USERS=2000` |
| Nhóm 5.000 người | < 1 s | **p50 401 ms · p95 634 ms · p99 662 ms · max 687 ms** (4.999 người nhận online) | ✅ | `make loadtest-biggroup USERS=5000` |
| Chống trùng `client_msg_id` | không trùng | Test e2e "replayed client_msg_id" + test thuộc tính 500 ca | ✅ | `make e2e`, `go test ./chatclient` |
| Seq liên tục khi gửi đồng thời | dense | Test e2e "concurrent senders produce a dense seq" | ✅ | `make e2e` |

Ghi chú:
- `duplicates_dropped` trong kết quả throughput bằng đúng số tin. Đây là điều mong đợi: người gửi nhận lại tin của chính mình hai lần, một lần qua `sent` và một lần qua fan-out (giúp các thiết bị khác của cùng user). Client bỏ bản thứ hai theo seq.
- Nhóm 5.000 người dùng chiến lược **pull** (`new_messages` rồi sync), nên thời gian đo được đã gồm cả một vòng sync của 5.000 client.

## 2. Cách tái hiện

```bash
make up                 # Postgres, Valkey, Redpanda
make env migrate        # .env + schema
make stack-load         # 2 gateway (8100, 8101) + relay + fanout + worker, cấu hình cho load test
make loadtest-connections USERS=10000
make loadtest-throughput  USERS=400  RATE=5
make loadtest-biggroup    USERS=5000
make chaos-gateway        USERS=1000
make observability      # Grafana http://localhost:3005 → dashboard chat-go
```

`stack-load` đặt `BCRYPT_ROUNDS=4` (đăng ký 10k user nhanh), nới rate limit và đặt `DB_MAX_CONNECTIONS=40`. Không dùng các giá trị này trong production.

## 3. Điểm nghẽn throughput và các bước đã làm

Quá trình tối ưu:

| Bước | Thay đổi | Kết quả |
|---|---|---|
| 1 | Ban đầu: lock + 4 câu riêng (insert, update conversation, insert outbox, update watermark), pool 10 | ~1.000 msg/s, send trung bình 0,62 s khi bão hoà |
| 2 | Gộp thành **1 câu CTE** (`chat.appendStatement`): còn 4 round-trip tính cả BEGIN/COMMIT | send giảm round-trip ~40% |
| 3 | `DB_MAX_CONNECTIONS=40` cho gateway | ~1.245 msg/s (máy đang tải nặng, load 58) |
| 4 | Đo lại khi máy bớt tải | **~2.200 msg/s** |

Wait event của Postgres khi bão hoà (`pg_stat_activity`): `LWLock:WALWrite`, `IPC:ProcarrayGroupUpdate`, `LWLock:BufferContent`, nhiều phiên `idle in transaction`. Nghĩa là **commit và fsync WAL** là giới hạn: mỗi tin là một transaction, và mỗi commit chờ WAL flush. Postgres dùng ~2,3 core. Phần còn lại của CPU dành cho các tiến trình khác trên cùng máy.

Cách đạt 20k msg/s trên cluster thật (chưa đo trên hạ tầng như vậy):

1. **Postgres riêng, ổ NVMe**, `wal_compression=on`, `commit_delay=50µs` + `commit_siblings=5` (group commit), `shared_buffers` 25% RAM. Một primary NVMe thường commit được 20–50k transaction nhỏ mỗi giây.
2. **`synchronous_commit=off` chỉ cho transaction gửi tin** (`SET LOCAL`), nếu chấp nhận rủi ro mất tối đa ~600 ms tin khi *Postgres* crash (không phải khi gateway crash). Client vẫn có `client_msg_id` để gửi lại, nhưng tin đã nhận `sent` thì không được mất, nên mặc định **không bật**. Đánh đổi này được ghi ở [ADR-1](adr/0001-delivery-guarantees.md).
3. **Gom ghi ở gateway**: gom các `send` trong 1–2 ms thành một transaction cho nhiều hội thoại (giống group commit ở tầng ứng dụng). Hướng mở rộng tự nhiên, chưa làm.
4. **Chia shard**: nhiều cụm Postgres theo `conversation_id`, mỗi cụm có relay riêng. Kafka key vẫn là `conversation_id`.
5. Relay hiện là một leader. Tại 20k msg/s, mỗi lô 500 dòng cần ~25 ms (SELECT, produce, UPDATE). Đủ, nhưng sát. Có thể chia outbox theo `conversation_id % N` với N advisory lock.

## 4. Kết nối: vì sao 48 KiB

- 3 goroutine mỗi kết nối (read, write, flush receipt): ~8 KiB stack mỗi goroutine lúc đầu, cộng buffer đọc/ghi của `coder/websocket` và `bufio` của `net/http`.
- Muốn xuống < 10 KiB thì chuyển sang epoll (`gobwas/ws` + netpoll), để không còn goroutine cho mỗi kết nối nhàn rỗi. [ADR-9](adr/0009-memory-per-connection.md) giải thích vì sao chưa làm: 48 KiB × 33k kết nối/node ≈ 1,6 GiB vẫn vừa một pod 3 GiB.
- `SERVER_MAX_CONNECTIONS` phải lớn hơn số socket mong muốn (mặc định của framework là 8.192).
- Kernel: `ulimit -n` ≥ 100k cho pod. Khi giữ > 60k kết nối ra ngoài trên một IP thì cần thêm dải `net.ipv4.ip_local_port_range` cho máy tạo tải.

## 5. Giới hạn đã biết

- Nhóm rất đông mà nhiều người gửi cùng lúc bị tuần tự hoá ở row lock của hội thoại: mỗi transaction ~2–5 ms, tức ~200–500 tin/s cho **một** hội thoại. Chat thực tế hiếm khi chạm mức này. Hướng giải quyết nằm ở [ADR-2](adr/0002-per-conversation-seq.md).
- Fan-out một tin tới nhóm 10.000 người tốn ~10 lô `SMEMBERS` mỗi tin. Với nhóm lớn mà gửi liên tục, nên cache route ở fan-out.
