package relay

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/git2-project/git2-runner/app/internal/cisvc/testdb"
)

// The database is shared, so the test dates its own delivered rows back to
// 1970 and prunes with a cutoff in 1971: no other test's row can match.
func TestPruneDeletesOnlyOldDeliveredEvents(t *testing.T) {
	for _, mode := range testdb.Modes {
		t.Run(string(mode), func(t *testing.T) {
			pool := testdb.Open(t, mode)
			ids := addEvents(t, pool, 6)
			old, recent, pending := ids[:4], ids[4], ids[5]
			setPublished(t, pool, old, "1970-01-02")
			setPublished(t, pool, []int64{recent}, "now")
			cutoff := time.Date(1971, 1, 1, 0, 0, 0, 0, time.UTC)

			// Batches of 3 delete 3, then 1, then stop.
			n, err := prune(t.Context(), pool, cutoff, 3)
			if err != nil {
				t.Fatal(err)
			}
			if n != 4 {
				t.Errorf("deleted %d, want the 4 old delivered events", n)
			}
			if left := remaining(t, pool, ids); !slices.Equal(left, []int64{recent, pending}) {
				t.Errorf("left %v, want the recent delivered event and the pending one %v", left, []int64{recent, pending})
			}
			// Nothing more to do.
			if n, err := prune(t.Context(), pool, cutoff, 3); err != nil || n != 0 {
				t.Errorf("second prune deleted %d, %v; want 0", n, err)
			}
		})
	}
}

// A pending event is never deleted, however old.
func TestPruneKeepsOldPendingEvents(t *testing.T) {
	pool := testdb.Open(t, testdb.Direct)
	ids := addEvents(t, pool, 1)
	if _, err := pool.Exec(t.Context(), `UPDATE ci_svc.outbox SET created_at = '1970-01-02' WHERE id = $1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := prune(t.Context(), pool, time.Date(1971, 1, 1, 0, 0, 0, 0, time.UTC), 10); err != nil {
		t.Fatal(err)
	}
	if left := remaining(t, pool, ids); len(left) != 1 {
		t.Fatal("an undelivered event was deleted")
	}
}

func setPublished(t *testing.T, pool *pgxpool.Pool, ids []int64, at string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `UPDATE ci_svc.outbox SET published_at = $2::timestamptz WHERE id = ANY($1::bigint[])`, ids, at); err != nil {
		t.Fatal(err)
	}
}

func remaining(t *testing.T, pool *pgxpool.Pool, ids []int64) []int64 {
	t.Helper()
	rows, err := pool.Query(context.WithoutCancel(t.Context()), `SELECT id FROM ci_svc.outbox WHERE id = ANY($1::bigint[]) ORDER BY id`, ids)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		got = append(got, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}
