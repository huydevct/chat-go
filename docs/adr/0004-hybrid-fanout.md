# ADR-4: Fan-out lai: push cho nhóm nhỏ, pull cho nhóm lớn

- **Trạng thái:** Accepted
- **Ngày:** 2026-12-08

## Bối cảnh

Nhóm 5.000 người phải nhận tin trong < 1 s. Đẩy nguyên tin tới 5.000 socket với tần suất cao tốn băng thông Valkey và buffer gateway.

## Quyết định

- Nhóm ≤ `FANOUT_BIG_GROUP` (500): frame `message` chứa nguyên tin (fan-out khi ghi).
- Nhóm lớn hơn: frame `new_messages {conversation_id, seq}` (~60 byte), client tự `sync` (fan-out khi đọc).
- Receipt và typing không phát cho nhóm > `RECEIPT_FANOUT_LIMIT` (100).

## Hệ quả

- (+) Đo được: nhóm 5.000 người, p99 662 ms, max 687 ms (gồm cả vòng sync).
- (+) Nhiều tin liên tiếp vào nhóm lớn được gộp lại, vì client đang sync thì các gợi ý mới chỉ đặt cờ `syncAgain`.
- (−) Nhóm lớn có thêm một round-trip đọc DB cho mỗi client. Đọc theo PK, rẻ, và có thể đặt read replica.
- Ngưỡng 500 là cấu hình, nên chỉnh theo kích thước tin trung bình và băng thông.
