# ADR-1: At-least-once phía server + chống trùng phía client, ack 2 tầng

- **Trạng thái:** Accepted
- **Ngày:** 2026-12-08

## Bối cảnh

Mục tiêu "0 tin mất" và "hiển thị đúng một lần". Exactly-once xuyên suốt mạng không khả thi, nên phải kết hợp at-least-once với idempotency.

## Quyết định

- **Server ack (`sent`)** chỉ gửi sau COMMIT. Client giữ tin ở trạng thái pending cho tới khi nhận ack, và gửi lại với **cùng** `client_msg_id` sau mỗi lần reconnect.
- **Idempotency khi ghi**: UNIQUE `(conversation_id, sender_id, client_msg_id)` + `ON CONFLICT DO NOTHING`. Bản gửi lại nhận về tin gốc (`duplicate: true`).
- **Transactional outbox**: sự kiện được ghi cùng transaction với tin. Relay publish theo kiểu at-least-once (đánh dấu sau khi Kafka ack). Fan-out chỉ commit offset sau khi publish tới Valkey.
- **Dedup khi hiển thị**: client bỏ `seq ≤ last_seq`.
- **Delivery ack (`ack`)**: watermark `last_delivered_seq`, phục vụ receipt "đã nhận". Không dùng để retry, vì việc retry đã do sync đảm nhiệm.
- `synchronous_commit` giữ `on`: tin đã `sent` thì không được mất kể cả khi Postgres crash.

## Hệ quả

- (+) Chứng minh được bằng test: thuộc tính 500 ca, e2e replay, chaos kill gateway với 0 tin mất.
- (−) Fan-out có thể giao trùng (relay hoặc fanout crash), tốn băng thông nhưng không sai.
- (−) Mỗi tin là một transaction có fsync, đây là giới hạn throughput ([performance.md §3](../performance.md#3-điểm-nghẽn-throughput-và-các-bước-đã-làm)).
- Phương án bị loại: ack sau khi publish lên Kafka (không cần outbox) vì crash giữa DB commit và produce sẽ làm mất sự kiện. 2PC thì phức tạp và chậm.
