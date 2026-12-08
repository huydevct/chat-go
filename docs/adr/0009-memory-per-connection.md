# ADR-9: Goroutine cho mỗi kết nối (coder/websocket), chưa dùng epoll

- **Trạng thái:** Accepted
- **Ngày:** 2026-12-08

## Bối cảnh

ROADMAP cân nhắc hai cách: goroutine cho mỗi kết nối, hoặc epoll (`gobwas/ws` + netpoll) để tiết kiệm RAM.

## Quyết định

Dùng `github.com/coder/websocket` với 3 goroutine mỗi kết nối (read, write, flush receipt), chạy trên `net/http` server của Laravel for Go.

## Hệ quả

- Đo được: **~48 KiB RSS mỗi kết nối** (10.000 kết nối: +471 MiB, 30.249 goroutine).
- 100k kết nối / 3 node ≈ 1,6 GiB mỗi node: vừa pod 3 GiB. Mục tiêu đạt được mà không cần epoll.
- (+) Code đơn giản, dùng `context`, tích hợp với server, middleware và shutdown của framework.
- (−) Gấp ~4–5 lần mức tối ưu của epoll (~10 KiB). Khi cần > 50k kết nối mỗi node, chuyển `realtime.Conn` sang netpoll. `Hub`, router và protocol không phải đổi.
- Giảm thêm được mà không cần epoll: gộp `flushLoop` vào `writeLoop` (bớt một goroutine), dùng buffer đọc nhỏ hơn.
