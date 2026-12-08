# ADR-2: Cấp seq theo hội thoại bằng khoá dòng Postgres

- **Trạng thái:** Accepted
- **Ngày:** 2026-12-08

## Bối cảnh

Cần `seq` tăng dần và **liên tục** (dense) trong mỗi hội thoại, để client phát hiện thiếu tin. Có hai lựa chọn: `UPDATE conversations SET last_seq = last_seq + 1` (khoá dòng), hoặc `INCR` của Valkey.

## Quyết định

Khoá dòng: `SELECT last_seq … FOR UPDATE`, rồi một câu CTE ghi tin với `seq = last_seq + 1` và cập nhật `last_seq`, cùng một transaction.

## Hệ quả

- (+) Seq và tin được commit nguyên tử. Không bao giờ có seq "bị đốt" (INCR thành công nhưng insert lỗi sẽ tạo lỗ hổng, và client sẽ sync mãi một seq không tồn tại).
- (+) Không phụ thuộc Valkey trên đường ghi. Valkey mất dữ liệu cũng không làm seq lùi lại.
- (+) Tin trùng không tốn seq (`ON CONFLICT` thì CTE không cập nhật `last_seq`).
- (−) Ghi trong **một** hội thoại bị tuần tự hoá: mỗi transaction ~2–5 ms, tức trần ~200–500 tin/s cho một hội thoại. Các hội thoại khác nhau thì không ảnh hưởng nhau. Test e2e `TestConcurrentSendersGetDenseSequence` xác nhận seq liên tục khi gửi đồng thời.
- Khi một nhóm khổng lồ cần nhiều hơn: gom nhiều tin của cùng hội thoại vào một transaction ở gateway (batch insert, cấp một dải seq), hoặc cấp seq bằng Valkey `INCRBY` kèm cơ chế "tombstone" cho seq bị đốt.
