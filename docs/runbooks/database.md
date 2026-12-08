# Runbook: Postgres

## Chậm / quá tải

```sql
-- Transaction đang chờ gì
select wait_event_type, wait_event, state, count(*) from pg_stat_activity group by 1,2,3 order by 4 desc;
-- Transaction dài (giữ khoá conversations?)
select pid, now() - xact_start as age, state, left(query, 120) from pg_stat_activity
where xact_start is not null order by age desc limit 10;
-- Hội thoại nóng
select conversation_id, count(*) from messages where created_at > now() - interval '1 minute'
group by 1 order by 2 desc limit 10;
```

| Wait event | Ý nghĩa | Xử lý |
|---|---|---|
| `LWLock:WALWrite`, `IO:WALSync` | Giới hạn fsync khi commit | Ổ nhanh hơn. `commit_delay`/`commit_siblings` (group commit). Xem [performance.md §3](../performance.md#3-điểm-nghẽn-throughput-và-các-bước-đã-làm) |
| `Lock:tuple` / `Lock:transactionid` trên `conversations` | Nhiều người gửi vào một hội thoại | Đúng thiết kế ([ADR-2](../adr/0002-per-conversation-seq.md)). Nếu kéo dài, tìm client spam (rate limit) |
| `ClientRead` + `idle in transaction` | Pool app hết, hoặc app chậm giữa các câu | CPU gateway, `DB_MAX_CONNECTIONS` |

Kiểm tra outbox phình to: `select count(*) from outbox where published_at is null`. Bảng lớn mà đã publish hết thì `outbox:prune` không chạy (CronJob scheduler hỏng).

## Đầy đĩa

1. `select pg_size_pretty(pg_total_relation_size('messages'))`, `… ('outbox')`.
2. Outbox lớn → `kubectl -n chat exec deploy/chat-relay -- /app/app outbox:prune --keep=10m`.
3. Mở rộng PVC (local-path không hỗ trợ mở rộng → chuyển dữ liệu sang PV lớn hơn, hoặc dùng StorageClass có `allowVolumeExpansion`).

## Khôi phục từ backup

1. Dừng ghi: `kubectl -n chat scale deploy/chat-gateway deploy/chat-relay --replicas=0`.
2. Khôi phục (CloudNativePG: tạo Cluster mới với `bootstrap.recovery` tới thời điểm T; pg_dump: `pg_restore -d chat`).
3. Xoá các dòng outbox chưa publish có `created_at` > T (nếu còn), vì chúng thuộc tương lai đã mất.
4. Khởi động lại relay và gateway.
5. **Hệ quả với client:** tin sau T mất khỏi server, và seq sau T sẽ được cấp lại. Client đang giữ cursor > `last_seq` mới sẽ bỏ các tin mới có seq ≤ cursor (coi là trùng). Cách xử lý: tăng `last_seq` của mọi hội thoại vượt qua mọi cursor có thể có trước khi mở lại, để tạo khoảng trống mà client sẽ sync qua:
   ```sql
   update conversations set last_seq = last_seq + 100000;  -- seq mới bắt đầu sau khoảng trống
   ```
   Lỗ hổng seq làm client sync. Sync trả các tin thật (seq ≤ last_seq cũ) và tin mới, nên client hội tụ. Ghi lại sự cố, vì đây là trường hợp duy nhất "tin đã `sent` bị mất".
