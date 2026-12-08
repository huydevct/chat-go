# REST API

Prefix: `/api`. Gửi `Content-Type: application/json` và `Accept: application/json`. Mọi endpoint trừ `/auth/*` cần `Authorization: Bearer <access_token>`.

Lỗi có dạng chuẩn của Laravel for Go:

```json
{"message": "Conversation not found."}                                         // 4xx/5xx
{"message": "The title field is required.", "errors": {"title": ["…"]}}         // 422 validation
```

## Auth (throttle `AUTH_THROTTLE_PER_MINUTE`/IP, mặc định 20)

| Method | Path | Body | Trả về |
|---|---|---|---|
| POST | `/auth/register` | `name`, `email`, `password`, `password_confirmation` | 201 `{user, tokens}` |
| POST | `/auth/login` | `email`, `password` | 200 `{user, tokens}` · 401 |
| POST | `/auth/refresh` | `refresh_token` | 200 `{tokens}` · 401 (sai, hết hạn hoặc **đã dùng**: mọi token của user bị thu hồi) |

`tokens` = `{access_token, access_expires_at, refresh_token, refresh_expires_at, token_type: "Bearer"}`.

## Người dùng

| Method | Path | Trả về |
|---|---|---|
| GET | `/me` | `User` `{id, name, email, …}` |
| GET | `/users/{id}/presence` | `{user_id, online, last_seen}` |
| GET | `/notifications` | `{notifications: [...]}`: 50 push notification (mock) gần nhất |

## Hội thoại

| Method | Path | Body / query | Trả về |
|---|---|---|---|
| GET | `/conversations` | — | `{conversations: [Summary]}`, mới cập nhật lên trước |
| POST | `/conversations` | `{kind:"direct", user_id}` hoặc `{kind:"group", title, member_ids:[…]}` (≤ 10.000) | 201 `Summary`. Hội thoại direct đã tồn tại thì trả lại hội thoại cũ |
| GET | `/conversations/{id}` | — | `Summary` · 404 nếu không phải thành viên |

`Summary`:

```json
{"id": 4114, "kind": "group", "title": "Docs", "last_seq": 1, "member_count": 1, "role": "admin",
 "last_delivered_seq": 0, "last_read_seq": 0, "unread_count": 1, "updated_at": "2026-12-08T05:10:09.566321Z"}
```

## Tin nhắn

| Method | Path | Body / query | Trả về |
|---|---|---|---|
| GET | `/conversations/{id}/messages` | `after_seq` (sync tiến) **hoặc** `before_seq` (lịch sử lùi), `limit` ≤ 200 (mặc định 200) | `{messages: [...] (seq tăng dần), has_more}` |
| POST | `/conversations/{id}/messages` | `{client_msg_id: UUID, body}` | **201** `{message, duplicate:false}` · **200** `{message, duplicate:true}` khi gửi lại. Throttle 600/phút |
| PUT | `/conversations/{id}/read` | `{seq}` | `Watermark` `{conversation_id, user_id, last_delivered_seq, last_read_seq}` |
| POST | `/sync` | `{cursors: {"12": 40}, limit}` | `{deltas: [{conversation_id, last_seq, messages, has_more}]}` |

Không truyền `after_seq` lẫn `before_seq` thì trả trang mới nhất.

## Thành viên

| Method | Path | Body | Trả về |
|---|---|---|---|
| GET | `/conversations/{id}/members` | — | `{members: [{user_id, name, role, last_delivered_seq, last_read_seq}]}` |
| POST | `/conversations/{id}/members` | `{user_ids: [...]}` (≤ 1.000/lần) | danh sách thành viên mới · 403 `not_admin` · 422 `not_group`/`group_too_large` |
| DELETE | `/conversations/{id}/members/{user}` | — | 204. Admin xoá người khác, hoặc tự rời nhóm |

## Hệ thống

| Path | Ở đâu | Ý nghĩa |
|---|---|---|
| `GET /up` | cổng HTTP | Health check (200 khi app đã khởi động) |
| `GET /ws` | cổng HTTP | WebSocket ([protocol.md](protocol.md)) |
| `GET /metrics` | **`METRICS_ADDR`** (`:9100`), không qua ingress | Prometheus |

## Ví dụ curl

```bash
B=http://127.0.0.1:8100/api
TOK=$(curl -s -X POST $B/auth/login -H 'Content-Type: application/json' \
  -d '{"email":"ada@example.com","password":"password123"}' | jq -r .tokens.access_token)
curl -s -X POST $B/conversations -H "Authorization: Bearer $TOK" -H 'Content-Type: application/json' \
  -d '{"kind":"direct","user_id":2}'
curl -s -X POST $B/conversations/1/messages -H "Authorization: Bearer $TOK" -H 'Content-Type: application/json' \
  -d "{\"client_msg_id\":\"$(uuidgen)\",\"body\":\"xin chào\"}"
curl -s "$B/conversations/1/messages?after_seq=0" -H "Authorization: Bearer $TOK"
```
