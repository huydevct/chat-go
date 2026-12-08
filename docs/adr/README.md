# Architecture Decision Records

Định dạng: Bối cảnh, Quyết định, Hệ quả. Trạng thái: **Accepted** (2026-12-08).

| ADR | Quyết định |
|---|---|
| [ADR-0](0000-laravel-go-modular-monolith.md) | Laravel for Go, modular monolith, một binary nhiều vai trò |
| [ADR-1](0001-delivery-guarantees.md) | At-least-once phía server + chống trùng phía client, ack 2 tầng |
| [ADR-2](0002-per-conversation-seq.md) | Cấp seq theo hội thoại bằng khoá dòng Postgres |
| [ADR-3](0003-gateway-routing.md) | Định tuyến giữa các gateway bằng registry Valkey + kênh pub/sub riêng mỗi node |
| [ADR-4](0004-hybrid-fanout.md) | Fan-out lai: push cho nhóm nhỏ, pull cho nhóm lớn |
| [ADR-5](0005-sync-on-reconnect.md) | Đồng bộ khi kết nối lại bằng cursor theo hội thoại |
| [ADR-6](0006-watermark-receipts.md) | Read/delivered receipt dạng watermark, gom ghi |
| [ADR-7](0007-storage-postgres-hash-partitions.md) | Lưu trữ Postgres, partition hash theo conversation_id |
| [ADR-8](0008-backpressure.md) | Backpressure: buffer giới hạn, đầy thì ngắt |
| [ADR-9](0009-memory-per-connection.md) | Goroutine cho mỗi kết nối (coder/websocket), chưa dùng epoll |
| [ADR-10](0010-security.md) | Bảo mật: JWT ngắn hạn, refresh xoay vòng, rate limit nhiều tầng |
