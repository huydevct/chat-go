# ADR-10: Bảo mật: JWT ngắn hạn, refresh xoay vòng, rate limit nhiều tầng

- **Trạng thái:** Accepted
- **Ngày:** 2026-12-08

## Bối cảnh

Gateway nhận rất nhiều request và kết nối. Không thể tra DB ở mỗi frame, nhưng vẫn phải thu hồi được quyền truy cập.

## Quyết định

- Access JWT HS256, 15 phút, kiểm tra cục bộ (`iss`, `exp` bắt buộc, chỉ HS256). Secret là `JWT_SECRET`, dự phòng bằng `APP_KEY`.
- Refresh token là 32 byte ngẫu nhiên, DB lưu SHA-256. **Xoay vòng** mỗi lần dùng. Dùng lại token đã xoay thì thu hồi mọi token của user (phát hiện rò rỉ).
- Rate limit: Cloudflare (edge), `ThrottleAuth` 20/phút/IP, 600 tin/phút/user (HTTP), token bucket 20/s cho mỗi WebSocket.
- Giới hạn kích thước: body 4.000 byte, frame 64 KiB, nhóm 10.000 người, thêm 1.000 người mỗi lần.
- Kiểm tra Origin cho WebSocket. Metrics chỉ ở cổng nội bộ. Container distroless, nonroot, root FS chỉ đọc. NetworkPolicy default-deny.
- E2E encryption: ngoài phạm vi.

## Hệ quả

- (+) Không tra DB khi xác thực. Thu hồi có hiệu lực trong ≤ 15 phút.
- (−) Kết nối WebSocket đã mở vẫn sống sau khi token hết hạn. Muốn cắt ngay thì cần thêm frame `reauth` hoặc đóng kết nối khi user bị khoá (publish lệnh tới node qua `route:u`).
- (−) Token nằm trong query string khi mở WebSocket. Đã giảm thiểu bằng TTL ngắn và hướng dẫn tắt log query ([deployment-cloudflare.md](../deployment-cloudflare.md)).
