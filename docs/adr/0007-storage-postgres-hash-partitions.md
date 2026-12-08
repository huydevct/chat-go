# ADR-7: Lưu trữ Postgres, partition hash theo conversation_id

- **Trạng thái:** Accepted
- **Ngày:** 2026-12-08

## Bối cảnh

Cần lưu tin bền vững, truy vấn theo khoảng seq, chống trùng bằng unique, và có transaction cùng outbox.

## Quyết định

- `messages` PARTITION BY HASH (`conversation_id`), 16 partition, PK `(conversation_id, seq)`.
- Không đặt FK từ `messages` sang `conversations` (tránh khoá `KEY SHARE` trên đường nóng). Chỉ `chat.appendMessage` ghi vào bảng này.
- Tiêu chí chuyển sang ScyllaDB/Cassandra: WAL > ~150 MB/s kéo dài, `messages` > 5 TB, hoặc p99 commit > 20 ms dù đã tinh chỉnh (chi tiết ở [database.md §6](../database.md#6-kích-thước-giữ-dữ-liệu-mở-rộng)).

## Hệ quả

- (+) Transaction ACID giữa tin, seq và outbox. Đây là nền tảng của ADR-1 và ADR-2.
- (+) Mỗi truy vấn đọc chỉ chạm một partition. Vacuum và index được chia nhỏ.
- (−) Một primary ghi giới hạn throughput (đo được ~2.200 msg/s trên laptop dùng chung). Mở rộng tiếp bằng shard hoặc chuyển store.
- (−) Đổi số partition phải tạo bảng mới.
