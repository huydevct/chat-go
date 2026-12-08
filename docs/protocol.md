# Giao thức WebSocket

- Endpoint: `GET /ws?token=<access_token>`. Có thể truyền token qua header `Authorization: Bearer <access_token>`.
- Mỗi frame là **một message text chứa một object JSON**. Message nhị phân bị từ chối (`bad_frame`).
- Frame client gửi lên tối đa 64 KiB. Server gửi ping WebSocket mỗi 30 s, timeout ghi 10 s.
- Mọi frame có trường `type`. Struct Go tương ứng là `realtime.Frame` (`realtime/frames.go`), dùng chung cho cả hai chiều. Trường không dùng sẽ bị bỏ khỏi JSON.

## Client → server

| `type` | Trường | Ý nghĩa | Server trả lời |
|---|---|---|---|
| `send` | `conversation_id`, `client_msg_id` (UUID, nên dùng v7), `body` | Gửi tin | `sent` hoặc `error` (kèm `client_msg_id`) |
| `ack` | `conversation_id`, `seq` | Đã nhận tới `seq` (delivery receipt) | (không trả, gom 1 s) |
| `read` | `conversation_id`, `seq` | Đã đọc tới `seq` | (không trả, gom 1 s) |
| `sync` | `cursors` `{"<conversation_id>": last_seq}`, `limit` (tuỳ chọn, ≤ 200), `id` (tuỳ chọn) | Xin phần còn thiếu | nhiều `sync_batch`, rồi `sync_done` |
| `typing` | `conversation_id` | Đang gõ (best-effort) | — |
| `ping` | `id` (tuỳ chọn) | Ping ở tầng ứng dụng | `pong {id}` |

## Server → client

| `type` | Trường | Khi nào |
|---|---|---|
| `hello` | `node`, `conn_id`, `user_id` | Ngay sau khi kết nối. Client nên `sync` và gửi lại các tin pending |
| `sent` | `conversation_id`, `client_msg_id`, `seq`, `message`, `duplicate` | Server ack: tin **đã commit**. `duplicate: true` nghĩa là `client_msg_id` này đã được lưu từ trước, và `message` là bản gốc |
| `message` | `conversation_id`, `seq`, `message` | Tin mới (gồm cả tin của chính mình, gửi từ thiết bị khác hoặc qua fan-out) |
| `new_messages` | `conversation_id`, `seq` | Nhóm lớn (> 500): "đã có tin tới `seq`", client tự `sync` |
| `sync_batch` | `id`, `delta` `{conversation_id, last_seq, messages[], has_more}` | Một hội thoại có tin mới, theo thứ tự seq tăng dần |
| `sync_done` | `id` | Hết phần trả lời cho một `sync`. Còn delta `has_more` thì gửi `sync` tiếp |
| `receipt` | `conversation_id`, `receipt` `{conversation_id, user_id, last_delivered_seq, last_read_seq}` | Watermark của một thành viên vừa tăng (nhóm ≤ 100 người) |
| `typing` | `conversation_id`, `user_id` | Ai đó đang gõ |
| `pong` | `id` | Trả lời `ping` |
| `error` | `code`, `error`, `client_msg_id`?, `conversation_id`? | Lỗi của một frame |
| `reconnect` | `retry_after_ms` | Node sắp tắt (drain). Đóng socket, chờ `retry_after_ms`, kết nối lại |

`message` (models.Message):

```json
{"conversation_id": 12, "seq": 41, "sender_id": 7, "client_msg_id": "01939a3e-…",
 "kind": "text", "body": "hi", "created_at": "2026-12-08T04:31:07.123456Z"}
```

Tin hệ thống có `kind: "system"`, `sender_id: null` và `client_msg_id: null`.

## Mã lỗi (`error.code`)

| code | Khi nào | Client nên làm gì |
|---|---|---|
| `rate_limited` | Vượt token bucket (20 msg/s, burst 40) | Gửi lại sau 200 ms–1 s, **cùng `client_msg_id`** |
| `internal` | Lỗi DB hoặc lỗi tạm thời | Gửi lại, cùng `client_msg_id` |
| `conversation_not_found` | Không tồn tại hoặc không còn là thành viên | Bỏ tin, báo người dùng |
| `empty_body`, `body_too_large`, `invalid_client_msg_id` | Dữ liệu sai | Bỏ tin |
| `bad_frame`, `unknown_type` | Frame không đọc được | Lỗi của client |

## Mã đóng kết nối

| Mã | Lý do | Ý nghĩa |
|---|---|---|
| 1000 | normal | Đóng bình thường |
| 1001 | write failed / ping timeout | Không ghi được, hoặc client không trả lời ping |
| 1011 | registry unavailable | Valkey không sẵn sàng lúc đăng ký route |
| 1012 | node draining | Đóng 200 ms sau frame `reconnect` |
| 1013 | slow consumer | Buffer gửi (256 frame) đầy. Kết nối lại và `sync` |

Lỗi lúc upgrade (HTTP): `401` khi thiếu hoặc sai token; `403` khi Origin không nằm trong `WS_ALLOWED_ORIGINS`; `503` khi node đang drain hoặc chưa sẵn sàng (thử node hoặc endpoint khác).

## Quy tắc cho một client đúng

Thư viện mẫu là `chatclient.Session` (`chatclient/session.go`).

1. **Giữ `last_seq` cho mỗi hội thoại.** Nhận tin có `seq == last+1` thì hiển thị, rồi gửi `ack`. Nếu `seq ≤ last` thì bỏ (tin trùng). Nếu `seq > last+1` thì **không** hiển thị mà gửi `sync`.
2. **Mỗi tin gửi đi có một `client_msg_id` cố định.** Giữ tin trong danh sách pending cho tới khi nhận `sent` (hoặc `error` không thể retry). Mỗi lần `hello` thì gửi lại toàn bộ pending.
3. **Sau `hello` luôn `sync`** với cursor hiện có.
4. **Kết nối lại** với exponential backoff kèm full jitter. Nếu nhận `reconnect` thì chờ đúng `retry_after_ms`.
5. **Không tin vào thứ tự đến của frame giữa các hội thoại khác nhau.** Thứ tự chỉ được bảo đảm *trong* một hội thoại, nhờ seq.

## Ví dụ phiên làm việc

```text
→ (connect) /ws?token=…
← {"type":"hello","node":"gw-a","conn_id":"c-01J…","user_id":7}
→ {"type":"sync","cursors":{"12":40}}
← {"type":"sync_batch","delta":{"conversation_id":12,"last_seq":41,"messages":[{… "seq":41 …}],"has_more":false}}
← {"type":"sync_done"}
→ {"type":"ack","conversation_id":12,"seq":41}
→ {"type":"send","conversation_id":12,"client_msg_id":"0193…","body":"chào"}
← {"type":"sent","conversation_id":12,"client_msg_id":"0193…","seq":42,"message":{…}}
← {"type":"receipt","conversation_id":12,"receipt":{"conversation_id":12,"user_id":9,"last_delivered_seq":42,"last_read_seq":40}}
```
