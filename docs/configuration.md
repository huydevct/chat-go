# Cấu hình

Mọi cấu hình đọc từ biến môi trường (file `.env` khi chạy local; ConfigMap `chat-config` và Secret `chat-secrets` trên k8s). Mẫu nằm ở `.env.example`.

## Framework (Laravel for Go)

| Biến | Mặc định | Ghi chú |
|---|---|---|
| `APP_ENV` | `local` | `production` trên cluster. Trong production, `TrustHosts` chỉ nhận host của `APP_URL` |
| `APP_KEY` | — | **Secret.** `./app key:generate`. Cũng là JWT secret dự phòng |
| `APP_URL` | | URL công khai, ví dụ `https://chat.example.com` |
| `APP_DEBUG` | `true` | `false` trong production |
| `LOG_CHANNEL` / `LOG_LEVEL` | `stderr` / `info` | |
| `DATABASE_URL` | | **Secret.** `postgres://user:pass@host:5432/chat` |
| `DB_MAX_CONNECTIONS` | 10 | Pool pgx cho mỗi tiến trình. Gateway nên đặt 40 ([database.md §5](database.md#5-connection-pool)) |
| `REDIS_URL` | | **Secret** nếu có mật khẩu. Trỏ tới Valkey |
| `REDIS_DB` / `REDIS_CACHE_DB` | 0 / 1 | |
| `CACHE_STORE` | `redis` | Throttle dùng chung giữa các node nhờ cache này |
| `QUEUE_CONNECTION` | `redis` | Hàng đợi job push |
| `BROADCAST_CONNECTION` | `discard` | Không dùng broadcasting của framework |
| `SERVER_MAX_CONNECTIONS` | 8192 (framework) | **Phải tăng** cho gateway: `.env.example` đặt 50000. Mỗi WebSocket chiếm một chỗ |
| `SERVER_SHUTDOWN_TIMEOUT` | 20 (s) | Thời gian chờ request còn mở khi tắt |
| `TRUSTED_PROXIES` | (trống) | CIDR của load balancer/ingress, hoặc `*`. Để `r.IP()` (dùng cho throttle) là IP thật của client |
| `BCRYPT_ROUNDS` | 12 | Load test dùng 4 cho nhanh. **Không** hạ trong production |

## Ứng dụng

| Biến | Mặc định | Dùng ở | Tinh chỉnh |
|---|---|---|---|
| `JWT_SECRET` | `APP_KEY` | `tokens` | **Secret.** Đặt riêng để có thể xoay JWT secret mà không đổi `APP_KEY` |
| `JWT_ACCESS_TTL` | `15m` | | Ngắn thì thu hồi nhanh hơn nhưng phải refresh nhiều hơn |
| `JWT_REFRESH_TTL` | `720h` | | |
| `AUTH_THROTTLE_PER_MINUTE` | 20 | `/auth/*`, theo IP | |
| `NODE_ID` | `POD_NAME` → `hostname-pid` | Khoá route trong Valkey | Phải **duy nhất** giữa các gateway đang chạy. Trên k8s lấy tên pod |
| `WS_ALLOWED_ORIGINS` | (trống = chỉ cùng host) | Kiểm tra Origin | Danh sách pattern host, ví dụ `chat.example.com,*.example.com` |
| `WS_SEND_BUFFER` | 256 | Buffer mỗi kết nối | Lớn thì chịu burst tốt hơn nhưng tốn RAM: 256 × ~300 B ≈ 75 KiB khi đầy |
| `WS_SEND_RATE` / `WS_SEND_BURST` | 20 / 40 | Token bucket gửi tin và typing trên mỗi kết nối | |
| `WS_COMPRESSION` | false | permessage-deflate | Bật thì tiết kiệm băng thông nhưng tốn ~vài chục KiB RAM mỗi kết nối và thêm CPU |
| `WS_DRAIN_WINDOW` | `5s` (k8s: `10s`) | Rải các frame reconnect khi tắt | `preStop + window + SERVER_SHUTDOWN_TIMEOUT < terminationGracePeriodSeconds` |
| `RECEIPT_FLUSH` | `1s` | Gom ack/read | |
| `RECEIPT_FANOUT_LIMIT` | 100 | Nhóm lớn hơn không phát receipt và typing | |
| `FANOUT_DRIVER` | `kafka` | `kafka` hoặc `direct` (relay tự fan-out, không cần Kafka) | |
| `FANOUT_BIG_GROUP` | 500 | Ngưỡng chuyển từ push sang pull | |
| `PUSH_DELAY` | `5s` | Thời gian chờ trước khi push cho người offline (cũng là cửa sổ gộp) | |
| `KAFKA_BROKERS` | `127.0.0.1:19192` | Danh sách, phân cách bằng dấu phẩy | |
| `KAFKA_TOPIC` / `KAFKA_GROUP` | `chat.messages` / `fanout` | | |
| `KAFKA_PARTITIONS` / `KAFKA_REPLICAS` | 12 / 1 | Chỉ dùng khi **tạo** topic (`kafka:topic` hoặc relay tự tạo) | Production: replicas 3. Số partition giới hạn số bản `fanout:work` hữu ích |
| `METRICS_ADDR` | `:9100` | Listener `/metrics` riêng | Không mở ra Internet |

## Cờ dòng lệnh

| Lệnh | Cờ |
|---|---|
| `serve` | `--host`, `--port` |
| `outbox:relay` | `--sink=kafka\|direct`, `--batch=500`, `--idle=10ms` |
| `outbox:prune` | `--keep=1h` |
| `fanout:work`, `kafka:topic` | — |
| `migrate` | `--force` (bắt buộc trong production) |
