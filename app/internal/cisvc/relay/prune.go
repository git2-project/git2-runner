package relay

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// KeepPublished is how long a delivered event stays in ci_svc.outbox: as
// long as the inbox keeps the events it handled. Without a limit the table
// grows with every pipeline and job, in the database and in every backup.
// A pending event is never deleted, however old.
const KeepPublished = 7 * 24 * time.Hour

// pruneBatch caps one DELETE, so no long statement runs behind the
// transaction pooler.
const pruneBatch = 1000

// pruneSQL deletes up to $3 delivered events published before $1, with IDs
// after $2, oldest first. Delivered events are about as old as their IDs,
// so the primary key finds them. It returns how many went and the last ID.
const pruneSQL = `
WITH doomed AS (
	SELECT id FROM ci_svc.outbox
	WHERE published_at < $1 AND id > $2
	ORDER BY id
	LIMIT $3
), gone AS (
	DELETE FROM ci_svc.outbox o USING doomed d WHERE o.id = d.id RETURNING o.id
)
SELECT count(*), coalesce(max(id), 0) FROM gone`

// Prune deletes the events delivered more than keep ago and returns how
// many it deleted.
func Prune(ctx context.Context, pool *pgxpool.Pool, keep time.Duration) (int64, error) {
	return prune(ctx, pool, time.Now().Add(-keep), pruneBatch)
}

// prune deletes, in batches of batch, the events delivered before cutoff.
// Each batch starts after the last ID of the one before, so it reads each
// row at most once.
func prune(ctx context.Context, pool *pgxpool.Pool, cutoff time.Time, batch int) (int64, error) {
	var total, after int64
	for {
		var n, last int64
		if err := pool.QueryRow(ctx, pruneSQL, cutoff, after, batch).Scan(&n, &last); err != nil {
			return total, fmt.Errorf("delete delivered events: %w", err)
		}
		total += n
		if n < int64(batch) {
			return total, nil
		}
		after = last
	}
}

// RunPruner calls Prune one minute after it starts, then every hour, until
// ctx ends. It runs whether or not the relay does, so events delivered
// before a restart without subscribers still go. A failure is logged and
// tried again at the next hour.
func RunPruner(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, keep time.Duration) {
	runEvery(ctx, time.Minute, time.Hour, func(ctx context.Context) {
		n, err := Prune(ctx, pool, keep)
		switch {
		case err != nil && ctx.Err() == nil:
			log.WarnContext(ctx, "prune the outbox", slog.String("err", err.Error()))
		case n > 0:
			log.InfoContext(ctx, "pruned the outbox", slog.Int64("deleted", n), slog.String("older_than", keep.String()))
		}
	})
}

// runEvery calls f after first, then every interval, until ctx ends.
func runEvery(ctx context.Context, first, interval time.Duration, f func(context.Context)) {
	t := time.NewTimer(first)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		f(ctx)
		t.Reset(interval)
	}
}
