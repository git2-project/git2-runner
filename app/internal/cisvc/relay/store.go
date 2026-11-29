package relay

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// claimSQL claims the oldest unpublished rows. The partial index
// outbox_unpublished_idx covers it, so delivered rows are never scanned.
// SKIP LOCKED lets a second ci-svc replica take the next rows instead of
// waiting, so two relays never deliver the same rows at once. Only the
// claimed rows are locked: services writing new events never wait.
const claimSQL = `
SELECT id, event_id, event_type, aggregate_type, aggregate_id, payload::text, created_at
FROM ci_svc.outbox
WHERE published_at IS NULL
ORDER BY id
LIMIT $1
FOR UPDATE SKIP LOCKED`

const markSQL = `
UPDATE ci_svc.outbox
SET published_at = now()
WHERE id = ANY($1::bigint[]) AND published_at IS NULL`

// idleLimit makes the database end a claim whose relay went silent, for
// example a process stopped in a debugger. It must be longer than a pass:
// a pass waits at most DefaultCallTimeout per call.
const idleLimit = "5min"

// PGStore is the Store over ci_svc.outbox. A claim is a transaction that
// lives from Pending to Release; nothing else runs in it. It suits
// Supabase's transaction pooler, which keeps one server connection for the
// transaction. PGStore serves one relay: its methods must not run at once.
type PGStore struct {
	pool *pgxpool.Pool
	tx   pgx.Tx // the open claim, or nil
}

// NewPGStore returns a Store that uses pool.
func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{pool: pool}
}

// Pending implements Store.
func (s *PGStore) Pending(ctx context.Context, limit int) ([]Event, error) {
	if s.tx != nil {
		_ = s.tx.Rollback(ctx) // a Release was missed; never keep two claims
		s.tx = nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin claim: %w", err)
	}
	if _, err := tx.Exec(ctx, "SET LOCAL idle_in_transaction_session_timeout = '"+idleLimit+"'"); err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("limit claim: %w", err)
	}
	rows, err := tx.Query(ctx, claimSQL, limit)
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("query outbox: %w", err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Event, error) {
		var e Event
		err := row.Scan(&e.ID, &e.EventID, &e.EventType, &e.AggregateType, &e.AggregateID, &e.Payload, &e.OccurredAt)
		return e, err
	})
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("read outbox: %w", err)
	}
	if len(events) == 0 {
		return nil, tx.Rollback(ctx)
	}
	s.tx = tx
	return events, nil
}

// Release implements Store. Without a claim, only an empty list is
// accepted.
func (s *PGStore) Release(ctx context.Context, published []int64) error {
	tx := s.tx
	s.tx = nil
	if tx == nil {
		if len(published) > 0 {
			return errors.New("release: no claim to mark events in")
		}
		return nil
	}
	if len(published) > 0 {
		if _, err := tx.Exec(ctx, markSQL, published); err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return fmt.Errorf("update outbox: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit claim: %w", err)
	}
	return nil
}
