# Phát triển local

## Yêu cầu

- Go **1.27** (repo dùng generic method và package `uuid` của thư viện chuẩn)
- Docker và Docker Compose
- (tuỳ chọn) CLI `laravel`. Không có thì dùng `go run . <lệnh>`

## Khởi động

```bash
make up            # Postgres :5442, Valkey :6390, Redpanda :19192 (compose project "chat-go")
make env           # .env từ .env.example + APP_KEY mới
make migrate
make stack         # build bin/app, migrate, tạo topic, chạy 5 tiến trình nền
scripts/devstack.sh status
```

`scripts/devstack.sh` chạy cùng một binary với các vai trò khác nhau:

| Tên | Lệnh | Cổng | Metrics |
|---|---|---|---|
| gw-a | `NODE_ID=gw-a ./bin/app serve --port=8100` | 8100 | 9103 |
| gw-b | `NODE_ID=gw-b ./bin/app serve --port=8101` | 8101 | 9104 |
| relay | `./bin/app outbox:relay` | — | 9101 |
| fanout | `./bin/app fanout:work` | — | 9102 |
| queue | `./bin/app queue:work` | — | 9105 |

Log nằm ở `storage/logs/devstack/<tên>.log`, pid ở `storage/framework/devstack/`. Có thể `scripts/devstack.sh kill gw-b` để SIGKILL một tiến trình, rồi `start` để chạy lại những tiến trình đã chết.

Thay đổi biến môi trường cho một lần chạy: `WS_SEND_RATE=100 scripts/devstack.sh restart`.

## Chat qua 2 node bằng CLI

```bash
go build -o bin/chatcli ./cmd/chatcli
# Terminal 1 (node A)
bin/chatcli -profile ada register "Ada" ada@example.com secret123
# Terminal 2 (node B)
bin/chatcli -server http://127.0.0.1:8101 -profile bob register "Bob" bob@example.com secret123
# Terminal 1: mở DM với Bob (id in ra ở lệnh register), rồi chat
bin/chatcli -profile ada dm <bob_id>
bin/chatcli -profile ada chat <conversation_id>
# Terminal 2: Bob ở node B, dự phòng sang node A
bin/chatcli -server http://127.0.0.1:8101 -fallback http://127.0.0.1:8100 -profile bob chat <conversation_id>
```

Mỗi khi kết nối, CLI in `· connected to gateway gw-b`. Thử `scripts/devstack.sh kill gw-b`: Bob kết nối lại sang gw-a (`-fallback` thay cho load balancer khi chạy local), sync, và không mất tin nào. Trong production không cần `-fallback`, vì một hostname đứng sau load balancer hoặc Cloudflare đã trỏ tới mọi node.

Profile lưu ở `~/.chatcli/<profile>.json`, gồm token và cursor theo hội thoại. Lần mở sau chỉ sync phần còn thiếu.

## Observability local

```bash
make observability   # Prometheus :9095, Grafana :3005 (vào ẩn danh với quyền Admin, chỉ dùng local), Tempo :3200
```

Prometheus scrape các cổng metrics ở bảng trên qua `host.docker.internal`.

## Quy ước code

Theo `AGENTS.md`:

- Handler mỏng, mỗi resource một package, dùng các action CRUD.
- Logic nằm ở `chat` và các package miền khác.
- Kiểm tra API của Laravel for Go trong docs của đúng phiên bản đã cài (`$(go env GOMODCACHE)/go.laravel.com@v0.2.0/docs`), không đoán từ Laravel PHP.
- Trước khi commit: `make lint test`.
