// Package outbox relays the rows chat writes to the outbox table, in id
// order, to a sink (Kafka, or fan-out directly). A row is marked published
// only after the sink accepted it, so a crash between the two re-sends it:
// at-least-once, with duplicates removed by seq on the client.
package outbox

import (
	"context"
	"errors"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/db"

	"app/metrics"
)

type Row struct {
	ID        int64
	Topic     string
	Key       string
	Payload   string
	CreatedAt time.Time
}

type Sink func(ctx context.Context, rows []Row) error

// relayLock is the advisory lock that makes one relay the leader. Running a
// second relay is safe (it waits as a hot standby) and keeps per-conversation
// order, which two relays publishing batches in parallel could break.
const relayLock = 7_243_001

var ErrNotLeader = errors.New("outbox: another relay holds the lock")

// RelayOnce publishes up to batch unpublished rows and returns how many.
func RelayOnce(ctx context.Context, sink Sink, batch int) (int, error) {
	return db.TransactionValue(ctx, func(ctx context.Context) (int, error) {
		leader, err := db.SelectOne[bool](ctx, "select pg_try_advisory_xact_lock(?)", relayLock)
		if err != nil {
			return 0, err
		}
		if !leader {
			return 0, ErrNotLeader
		}

		rows, err := db.Select[Row](ctx, `
			select id, topic, key, payload::text as payload, created_at from outbox
			where published_at is null order by id limit ?`, batch)
		if err != nil || len(rows) == 0 {
			return 0, err
		}

		if err := sink(ctx, rows); err != nil {
			return 0, err
		}

		ids := make([]int64, len(rows))
		now := date.Now(ctx)
		for i, row := range rows {
			ids[i] = row.ID
			metrics.OutboxLag.Observe(now.Sub(row.CreatedAt).Seconds())
		}
		if _, err := db.Exec(ctx, "update outbox set published_at = ? where id in (?)", now, db.In(ids)); err != nil {
			return 0, err
		}
		metrics.OutboxPublished.Add(float64(len(rows)))

		return len(rows), nil
	})
}

// Prune deletes published rows older than keep; the outbox is a buffer, not
// an archive (the messages table is).
func Prune(ctx context.Context, keep time.Duration) (int64, error) {
	result, err := db.Exec(ctx, "delete from outbox where published_at is not null and published_at < ?", date.Now(ctx).Add(-keep))
	if err != nil {
		return 0, err
	}

	return result.RowsAffected()
}
