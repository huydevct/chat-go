# Tài liệu chat-go

Backend chat realtime (1–1 và nhóm) viết bằng **Laravel for Go** (`go.laravel.com` v0.2.0). Hệ thống đảm bảo tin tới nơi, đúng thứ tự, không trùng và chạy trên nhiều node WebSocket. Tài liệu này mô tả hệ thống *đúng như code hiện có*. Mỗi khẳng định về hiệu năng đều trích từ một lần đo thật (xem [performance.md](performance.md)).

## Đọc theo thứ tự

| # | Tài liệu | Nội dung |
|---|---|---|
| 1 | [architecture.md](architecture.md) | System design: các tiến trình, đường đi của một tin nhắn, vì sao chọn kiến trúc modular monolith |
| 2 | [database.md](database.md) | Schema Postgres, partition, index, khoá, các câu SQL quan trọng, kích thước và hướng mở rộng |
| 3 | [flows.md](flows.md) | Flow hoạt động từng bước (kèm sequence diagram): đăng nhập, gửi tin, fan-out, ack, read receipt, sync, reconnect, drain, push, thành viên nhóm |
| 4 | [code-guide.md](code-guide.md) | Logic code theo từng package, các hàm chính, các bất biến (invariant) mà code giữ |
| 5 | [protocol.md](protocol.md) | Giao thức WebSocket: các loại frame, trường dữ liệu, mã lỗi, quy tắc phía client |
| 6 | [api.md](api.md) | REST API: endpoint, request/response, mã lỗi |
| 7 | [configuration.md](configuration.md) | Toàn bộ biến môi trường và cách tinh chỉnh |
| 8 | [observability.md](observability.md) | Metrics, dashboard, SLO, cảnh báo burn-rate |
| 9 | [performance.md](performance.md) | Kết quả đo (Measured), cách tái hiện, điểm nghẽn và cách mở rộng |
| 10 | [testing.md](testing.md) | Unit, feature, property, e2e, load test, chaos test |
| 11 | [development.md](development.md) | Chạy local: compose, devstack 2 node, CLI client |
| 12 | [deployment-kubernetes.md](deployment-kubernetes.md) | Deploy lên k3s/k8s: manifest, Argo CD, HPA, PDB, NetworkPolicy, rollout không mất tin |
| 13 | [deployment-cloudflare.md](deployment-cloudflare.md) | Đưa ra Internet qua Cloudflare (Tunnel hoặc proxy), WebSocket, timeout, WAF, rate limit |
| — | [adr/](adr/README.md) | 11 quyết định kiến trúc (ADR-0 → ADR-10) |
| — | [runbooks/](runbooks/README.md) | Xử lý sự cố theo từng cảnh báo |

## Tóm tắt một trang

- **Một binary, nhiều vai trò.** `app serve` chạy HTTP API và WebSocket gateway; `app outbox:relay` đẩy outbox lên Redpanda; `app fanout:work` đọc Kafka và đẩy tin tới đúng gateway; `app queue:work` chạy job push notification; `app schedule:run` dọn outbox.
- **Lưu một lần, giao ít nhất một lần.** Tin được ghi trong *một* transaction: chèn tin, tăng `last_seq`, ghi outbox, cập nhật watermark của người gửi. `client_msg_id` chống ghi trùng. Phía client, `seq` lặp lại bị bỏ, nên mỗi tin hiển thị đúng một lần.
- **`seq` liên tục theo hội thoại.** Seq được cấp dưới khoá dòng `conversations`, nên không bao giờ có lỗ hổng. Client thấy seq nhảy cóc thì biết chắc đã thiếu tin và tự sync.
- **Định tuyến giữa các node** qua Valkey. `route:u:{uid}` lưu tập node đang giữ kết nối của user, `node:alive:{node}` có TTL 15 s, và mỗi node có một kênh pub/sub `gw:{node}`.
- **Fan-out lai.** Nhóm ≤ 500 người nhận nguyên tin (push). Nhóm lớn hơn chỉ nhận gợi ý `new_messages` rồi tự kéo về (pull).
- **Không mất tin khi một gateway chết.** Client tự kết nối lại với backoff + jitter, gửi lại các tin chưa có ack với cùng `client_msg_id`, rồi sync từ seq cuối cùng nó có. Đã kiểm chứng: SIGKILL một gateway giữa lúc tải 1.000 msg/s, **0 tin mất**.
