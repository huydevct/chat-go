# chat-go

Backend chat realtime (1–1 và nhóm) viết bằng Go trên **[Laravel for Go](https://laravel.com/go)**. Trọng tâm là **bảo đảm tin tới nơi**: không mất, không trùng, đúng thứ tự trong mỗi hội thoại, tự đồng bộ khi mất mạng, và chạy trên nhiều node WebSocket.

```
client ⇄ WebSocket ⇄ gateway ×N ──1 transaction──▶ Postgres (messages ×16 partition + outbox)
                        ▲                                  │
                        │ Valkey pub/sub gw:{node}          ▼ outbox:relay (leader)
                        └──────── fanout:work ◀── Redpanda chat.messages (key = conversation)
```

## Measured

Đo ngày 2026-12-08 trên **một laptop 12 core dùng chung**, toàn bộ stack và trình tạo tải chạy trên cùng máy. Chi tiết và cách tái hiện ở [docs/performance.md](docs/performance.md).

| Chỉ số | Mục tiêu | Đo được |
|---|---|---|
| RAM mỗi WebSocket | 100k kết nối / 3 node | **~48 KiB**, 3 goroutine (10k kết nối: +471 MiB). Suy ra 100k ≈ 1,6 GiB mỗi node |
| Latency từ lúc lưu tới người nhận ở node khác, 1.000 msg/s | p99 < 100 ms | **p50 42 ms, p99 95–99 ms** (lúc máy rảnh hơn: p99 46 ms) |
| Throughput | ≥ 20k msg/s | **~2.200 msg/s** khi bão hoà, giới hạn bởi fsync WAL của Postgres trên laptop. Chưa đạt; hướng mở rộng ở docs |
| SIGKILL một gateway giữa lúc tải | 0 tin mất | **0 / 24.708** tin mất (1.000 client, 500 reconnect) |
| Nhóm 5.000 người | < 1 s | **p99 662 ms**, max 687 ms |
| Gửi lại cùng `client_msg_id` | 1 bản | 1 bản (test e2e + test thuộc tính 500 ca) |
| Seq liên tục khi gửi đồng thời | dense | dense (test e2e) |

## Bắt đầu nhanh

```bash
make up env migrate     # Postgres, Valkey, Redpanda + .env + schema
make stack              # 2 gateway (:8100, :8101) + relay + fanout + worker
make e2e                # test end-to-end qua 2 node
go build -o bin/chatcli ./cmd/chatcli
bin/chatcli -profile ada register "Ada" ada@example.com secret123
```

Chat thử qua 2 node bằng CLI và cách chạy các load test: [docs/development.md](docs/development.md).

## Tài liệu

| | |
|---|---|
| [System design](docs/architecture.md) | Tiến trình, đường đi của tin, các bảo đảm |
| [Database](docs/database.md) | Schema, partition, SQL trên đường nóng, khoá |
| [Flow hoạt động](docs/flows.md) | 16 flow với sequence diagram: gửi, fan-out, ack, sync, drain, push… |
| [Logic code](docs/code-guide.md) | Từng package, hàm chính, bất biến |
| [WebSocket protocol](docs/protocol.md) · [REST API](docs/api.md) · [Cấu hình](docs/configuration.md) | |
| [Observability & SLO](docs/observability.md) · [Testing](docs/testing.md) | |
| [Deploy k3s/k8s + Argo CD](docs/deployment-kubernetes.md) · [Cloudflare](docs/deployment-cloudflare.md) | |
| [ADR](docs/adr/README.md) · [Runbooks](docs/runbooks/README.md) | |

## Stack

Go 1.27 · Laravel for Go v0.2.0 · PostgreSQL 18 · Valkey 9 · Redpanda (franz-go) · coder/websocket · Prometheus/Grafana · Docker (distroless) · k3s + Argo CD + kustomize · Cloudflare Tunnel.
