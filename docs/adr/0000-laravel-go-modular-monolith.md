# ADR-0: Laravel for Go, modular monolith, một binary nhiều vai trò

- **Trạng thái:** Accepted
- **Ngày:** 2026-12-08

## Bối cảnh

ROADMAP mô tả 5 service (gateway, chat-svc, fanout-worker, presence, push-worker) nói chuyện với nhau bằng gRPC. Yêu cầu của dự án là dùng **Laravel for Go**.

## Quyết định

- Một module Go (`app`), một binary. Vai trò được chọn bằng lệnh: `serve` (API + gateway), `outbox:relay`, `fanout:work`, `queue:work`, `schedule:run`.
- Biên giới module là **package Go** (`chat`, `realtime`, `fanout`, `push`, `outbox`, `stream`, `tokens`), không phải mạng. Gateway gọi thẳng `chat.SendMessage` trong cùng tiến trình.
- Phần nối giữa các vai trò đều là hạ tầng bền vững: Postgres (outbox), Kafka, Valkey pub/sub, Redis queue. Không có RPC đồng bộ giữa các tiến trình.
- Dùng framework cho: routing, validation, DB (pool và transaction có retry), Redis, queue, scheduler, console, test. **Không** dùng Reverb/broadcasting cho realtime.

## Hệ quả

- (+) Đường gửi tin mất 0 hop mạng giữa gateway và chat-svc. Đây là đường nóng nhất, nên p99 thấp hơn.
- (+) Một image, một pipeline CI, một bộ config. Deploy bằng 6 workload dùng chung image.
- (+) Vẫn mở rộng độc lập theo vai trò (replica khác nhau, HPA riêng cho gateway).
- (−) Không thể deploy riêng chat-svc mà không deploy gateway. Chấp nhận được vì chúng thay đổi cùng nhau.
- (−) Gateway giữ thêm pool DB. Đã tính trong [database.md §5](../database.md#5-connection-pool).
- Khi cần tách: `chat` đã có interface hẹp (`SendMessage`, `Sync`, `Mark*`), có thể bọc bằng gRPC mà không phải sửa `realtime`.
