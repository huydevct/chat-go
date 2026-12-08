# ADR-8: Backpressure: buffer giới hạn, đầy thì ngắt

- **Trạng thái:** Accepted
- **Ngày:** 2026-12-08

## Bối cảnh

Một client mạng chậm không được làm chậm người khác hay làm gateway hết RAM.

## Quyết định

- Mỗi kết nối có kênh gửi 256 frame (`WS_SEND_BUFFER`). `enqueue` không chặn: đầy thì đóng với mã 1013 `slow consumer`.
- Client reconnect và sync. Tin không mất.
- Sync dùng `enqueueWait` (chặn trên goroutine đọc của chính kết nối đó), vì client chủ động xin khối lượng này.
- Mỗi kết nối có token bucket gửi 20/s, burst 40. Frame vào tối đa 64 KiB.

## Hệ quả

- (+) RAM mỗi kết nối có trần cứng. `deliverLocal`, goroutine phục vụ cả node, không bao giờ bị chặn.
- (−) Client chậm kéo dài sẽ reconnect liên tục. Có metric `chat_ws_disconnects_total{reason="slow_consumer"}` và alert riêng.
- Phương án bị loại: buffer không giới hạn (OOM), bỏ frame âm thầm (client không biết mình thiếu tin cho tới tin kế tiếp).
