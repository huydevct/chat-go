# ADR-3: Định tuyến giữa các gateway bằng registry Valkey + kênh pub/sub riêng mỗi node

- **Trạng thái:** Accepted
- **Ngày:** 2026-12-08

## Bối cảnh

Người gửi và người nhận có thể ở hai node khác nhau. Các lựa chọn: broadcast mọi tin tới mọi node, topic Kafka riêng cho từng node, hoặc registry `user → node` cộng pub/sub.

## Quyết định

- `route:u:{uid}`: **SET** các node đang giữ kết nối của user (nhiều thiết bị).
- `node:alive:{node}`: TTL 15 s, heartbeat 5 s (tick `gateway-heartbeat`).
- Mỗi node SUBSCRIBE `gw:{node}`. Fan-out gom người nhận theo node, mỗi node một PUBLISH.
- Route trỏ tới node chết thì bị bỏ qua và dọn đi (`SREM`) khi fan-out gặp. Tick `gateway-repair-routes` (30 s) ghi lại route cục bộ sau khi Valkey khởi động lại.
- Node ID là tên pod (`POD_NAME`). Gateway chạy bằng **Deployment**, không cần StatefulSet.

## Hệ quả

- (+) Lưu lượng giữa các node tỉ lệ với số người nhận, không nhân với số node như broadcast.
- (+) Nhóm 5.000 người trên 3 node chỉ tốn 3 PUBLISH.
- (−) Pub/sub của Valkey là at-most-once. Frame có thể mất trong khoảng thời gian node chết mà TTL chưa hết. Chấp nhận được vì tin đã nằm trong DB và client sync khi reconnect (đo được 0 tin mất).
- (−) Valkey là điểm phụ thuộc của realtime. Mất Valkey thì không giao realtime được (tin vẫn được lưu, sẽ sync sau).
- Phương án bị loại: topic Kafka mỗi node (phải tạo và xoá topic theo vòng đời pod, latency cao hơn).
