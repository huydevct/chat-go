# ADR-5: Đồng bộ khi kết nối lại bằng cursor theo hội thoại

- **Trạng thái:** Accepted
- **Ngày:** 2026-12-08

## Bối cảnh

Client rớt mạng, đổi node, hoặc bị đóng vì chậm thì phải lấy lại đúng phần đã thiếu.

## Quyết định

- Client gửi `sync {cursors: {conversation_id: last_seq}}` sau mỗi `hello`, khi thấy seq nhảy cóc, và khi nhận `new_messages`.
- Server trả các `sync_batch` cho những hội thoại có `last_seq > max(cursor, joined_seq)`, mỗi lô ≤ 200 tin. `has_more` thì client gọi lại. Cuối cùng là `sync_done`.
- REST tương đương: `POST /api/sync`, `GET …/messages?after_seq=`.
- Không cần `sync_token` riêng cho danh sách hội thoại: hội thoại client chưa biết có cursor 0, nên sẽ tự xuất hiện trong delta.

## Hệ quả

- (+) Một cơ chế duy nhất cho mọi kiểu lỗi: reconnect, slow consumer, gateway chết, nhóm lớn.
- (+) Server không giữ trạng thái gì cho mỗi client giữa các lần kết nối.
- (−) Sync đầu tiên của thiết bị mới kéo toàn bộ lịch sử (theo trang). Client thật nên đặt cursor = `last_seq − N` cho các hội thoại cũ.
- (−) Câu đầu tiên của Sync quét mọi hội thoại của user. Ổn với vài nghìn hội thoại; nhiều hơn thì cần lọc theo `updated_at > lần sync trước`.
