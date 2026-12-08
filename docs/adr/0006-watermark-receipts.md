# ADR-6: Read/delivered receipt dạng watermark, gom ghi

- **Trạng thái:** Accepted
- **Ngày:** 2026-12-08

## Bối cảnh

Lưu trạng thái cho từng tin × từng người nhận tạo ra N×M dòng (nhóm 1.000 người × 1.000 tin = 1 triệu dòng).

## Quyết định

- `conversation_members.last_delivered_seq` và `last_read_seq`. Chỉ tăng (`WHERE watermark < seq`), không vượt `last_seq`.
- Gateway gom `ack`/`read` trong `RECEIPT_FLUSH` (1 s): mỗi hội thoại một UPDATE. Có `read` thì bỏ `delivered`.
- Watermark thay đổi thì phát frame `receipt` cho nhóm ≤ 100 người.
- Người gửi được đặt watermark bằng seq tin của mình ngay trong transaction gửi.

## Hệ quả

- (+) Một dòng cho mỗi (user, hội thoại). Số chưa đọc chỉ là một phép trừ.
- (+) Một loạt 50 ack chỉ tạo 1 UPDATE.
- (−) Không biểu diễn được "đọc tin 5 nhưng chưa đọc tin 4". Với chat tuần tự thì không cần.
- (−) Receipt trễ tối đa 1 s.
