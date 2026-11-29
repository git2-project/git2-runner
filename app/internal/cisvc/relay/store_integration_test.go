package relay

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/git2-project/git2-runner/app/internal/cisvc/testdb"
)

// The database is shared with other tests, which write outbox rows of
// their own, so these tests only look at and mark their own rows.

// addEvents writes n pending events and returns their row IDs in order.
// They are deleted when the test ends.
func addEvents(t *testing.T, pool *pgxpool.Pool, n int) []int64 {
	t.Helper()
	var ids []int64
	for range n {
		var id int64
		if err := pool.QueryRow(t.Context(), `
			INSERT INTO ci_svc.outbox (event_id, aggregate_type, aggregate_id, event_type, payload)
			VALUES ($1, 'pipeline', $2, 'ci.v1.PipelineFinished', $3::jsonb) RETURNING id`,
			uuid.New(), uuid.New(), `{"status":"PIPELINE_STATUS_SUCCESS"}`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM ci_svc.outbox WHERE id = ANY($1::bigint[])`, ids)
	})
	return ids
}

// mine returns the IDs of events that are among ids, in the order given.
func mine(events []Event, ids []int64) []int64 {
	var got []int64
	for _, e := range events {
		if slices.Contains(ids, e.ID) {
			got = append(got, e.ID)
		}
	}
	return got
}

func published(t *testing.T, pool *pgxpool.Pool, ids []int64) []int64 {
	t.Helper()
	rows, err := pool.Query(t.Context(),
		`SELECT id FROM ci_svc.outbox WHERE id = ANY($1::bigint[]) AND published_at IS NOT NULL ORDER BY id`, ids)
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
	return got
}

func TestPGStoreClaimsAndReleases(t *testing.T) {
	for _, mode := range testdb.Modes {
		t.Run(string(mode), func(t *testing.T) {
			pool := testdb.Open(t, mode)
			ctx := t.Context()
			ids := addEvents(t, pool, 3)
			a, b := NewPGStore(pool), NewPGStore(pool)

			got, err := a.Pending(ctx, 10_000)
			if err != nil {
				t.Fatal(err)
			}
			if m := mine(got, ids); !slices.Equal(m, ids) {
				t.Fatalf("Pending gave %v of our events, want %v in order", m, ids)
			}
			for _, e := range got {
				if slices.Contains(ids, e.ID) && (e.EventType != "ci.v1.PipelineFinished" || e.AggregateType != "pipeline" ||
					e.Payload == "" || e.OccurredAt.IsZero() || e.EventID == uuid.Nil) {
					t.Errorf("event %+v lacks a column", e)
				}
			}

			// A second replica skips what the first one holds, at once.
			other, err := b.Pending(ctx, 10_000)
			if err != nil {
				t.Fatal(err)
			}
			if m := mine(other, ids); len(m) != 0 {
				t.Errorf("a second relay got %v while the first held them", m)
			}
			if err := b.Release(ctx, nil); err != nil {
				t.Fatal(err)
			}

			if err := a.Release(ctx, ids[:2]); err != nil {
				t.Fatal(err)
			}
			if got := published(t, pool, ids); !slices.Equal(got, ids[:2]) {
				t.Errorf("published %v, want %v", got, ids[:2])
			}

			// The claim ended: the third event is pending again for anyone.
			again, err := b.Pending(ctx, 10_000)
			if err != nil {
				t.Fatal(err)
			}
			if m := mine(again, ids); !slices.Equal(m, ids[2:]) {
				t.Errorf("after the release, Pending gave %v, want %v", m, ids[2:])
			}
			if err := b.Release(ctx, nil); err != nil {
				t.Fatal(err)
			}
			if got := published(t, pool, ids); !slices.Equal(got, ids[:2]) {
				t.Errorf("releasing without marks published %v, want still %v", got, ids[:2])
			}
		})
	}
}

// A relay that stopped mid-pass (its context canceled) still marks what
// it delivered, as Relay.pass does with an uncanceled context.
func TestPGStoreReleaseAfterCancel(t *testing.T) {
	pool := testdb.Open(t, testdb.Direct)
	ids := addEvents(t, pool, 1)
	s := NewPGStore(pool)
	ctx, cancel := context.WithCancel(t.Context())
	if _, err := s.Pending(ctx, 10_000); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := s.Release(context.WithoutCancel(ctx), ids); err != nil {
		t.Fatal(err)
	}
	if got := published(t, pool, ids); !slices.Equal(got, ids) {
		t.Errorf("published %v, want %v", got, ids)
	}
}

func TestPGStoreReleaseWithoutClaim(t *testing.T) {
	s := &PGStore{}
	if err := s.Release(t.Context(), nil); err != nil {
		t.Errorf("Release(nil) without a claim: %v", err)
	}
	if err := s.Release(t.Context(), []int64{1}); err == nil {
		t.Error("Release with IDs but no claim: no error")
	}
}
