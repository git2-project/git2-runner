// Package artifacts keeps the files jobs store after their script
// succeeded: the bytes in the instance bucket under "ci/artifacts/", a row
// per artifact in ci_svc.artifacts, and an hourly sweep that deletes
// expired ones.
package artifacts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"gocloud.dev/blob"
	"gocloud.dev/gcerrors"
)

// Name is the one artifact a job stores in v0: a gzip-compressed tar of
// the workspace files that matched artifacts.paths.
const Name = "artifacts.tar.gz"

// DefaultMaxBytes is the largest artifact ci-svc accepts by default.
const DefaultMaxBytes = 100 << 20

var (
	// ErrNoBucket means ci-svc has no bucket configured, so it keeps no
	// artifacts.
	ErrNoBucket = errors.New("ci-svc has no bucket for artifacts")
	// ErrTooLarge means the artifact is larger than the limit.
	ErrTooLarge = errors.New("the artifact is larger than ci-svc's limit")
	// ErrNotFound means there is no such job or artifact, it expired, or
	// its bytes are gone from the bucket.
	ErrNotFound = errors.New("artifact not found")
	// ErrNoJob means no job has the ID.
	ErrNoJob = errors.New("no job has this ID")
)

// Artifact describes one stored artifact.
type Artifact struct {
	JobID     uuid.UUID
	Name      string
	Size      int64
	SHA256    string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// Service stores, lists, opens and expires artifacts. With a nil bucket it
// stores nothing and lists what the database still has.
type Service struct {
	pool   *pgxpool.Pool
	bucket *blob.Bucket
	max    int64
	log    *slog.Logger
}

// NewService returns a Service. bucket may be nil (artifacts off); max is
// the largest artifact in bytes.
func NewService(pool *pgxpool.Pool, bucket *blob.Bucket, maxBytes int64, log *slog.Logger) *Service {
	return &Service{pool: pool, bucket: bucket, max: maxBytes, log: log}
}

// Enabled reports whether ci-svc has a bucket to keep artifacts in. A nil
// Service has none.
func (s *Service) Enabled() bool { return s != nil && s.bucket != nil }

// MaxBytes is the largest artifact ci-svc accepts, or 0 when it keeps
// none. Runners get it with the job, to stop collecting past it.
func (s *Service) MaxBytes() int64 {
	if !s.Enabled() {
		return 0
	}
	return s.max
}

// objectKey is where a job's artifact lives, relative to the "ci/" prefix.
func objectKey(jobID uuid.UUID, name string) string {
	return "artifacts/" + jobID.String() + "/" + name
}

// Store writes r as the job's artifact, kept for keep, replacing an
// earlier one of the same job. The caller has checked that the job is the
// uploading runner's running job. More than the limit is ErrTooLarge, and
// nothing is kept.
func (s *Service) Store(ctx context.Context, jobID uuid.UUID, keep time.Duration, r io.Reader) (Artifact, error) {
	if s.bucket == nil {
		return Artifact{}, ErrNoBucket
	}
	key := objectKey(jobID, Name)
	// Canceling wctx before Close aborts the write: nothing is stored.
	wctx, abort := context.WithCancel(ctx)
	defer abort()
	w, err := s.bucket.NewWriter(wctx, key, &blob.WriterOptions{ContentType: "application/gzip"})
	if err != nil {
		return Artifact{}, fmt.Errorf("open artifact for writing: %w", err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(r, s.max+1))
	if err != nil || n > s.max {
		abort()
		_ = w.Close()
		if err != nil {
			return Artifact{}, fmt.Errorf("receive artifact: %w", err)
		}
		return Artifact{}, ErrTooLarge
	}
	if err := w.Close(); err != nil {
		return Artifact{}, fmt.Errorf("write artifact: %w", err)
	}
	a := Artifact{JobID: jobID, Name: Name, Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}
	err = s.pool.QueryRow(ctx, `
		INSERT INTO ci_svc.artifacts (id, job_id, name, object_key, size_bytes, sha256, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, now() + make_interval(secs => $7::float8))
		ON CONFLICT (job_id, name) DO UPDATE SET
			object_key = EXCLUDED.object_key, size_bytes = EXCLUDED.size_bytes, sha256 = EXCLUDED.sha256,
			created_at = now(), expires_at = EXCLUDED.expires_at
		RETURNING created_at, expires_at`,
		uuid.New(), jobID, Name, key, n, a.SHA256, keep.Seconds()).Scan(&a.CreatedAt, &a.ExpiresAt)
	if err != nil {
		return Artifact{}, fmt.Errorf("record artifact: %w", err)
	}
	return a, nil
}

// List returns the job's artifacts that have not expired, by name. A job
// that does not exist is ErrNoJob.
func (s *Service) List(ctx context.Context, jobID uuid.UUID) ([]Artifact, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ci_svc.jobs WHERE id = $1)`, jobID).Scan(&exists); err != nil {
		return nil, fmt.Errorf("find job: %w", err)
	}
	if !exists {
		return nil, ErrNoJob
	}
	rows, err := s.pool.Query(ctx, `
		SELECT job_id, name, size_bytes, sha256, created_at, expires_at FROM ci_svc.artifacts
		WHERE job_id = $1 AND expires_at > now() ORDER BY name`, jobID)
	if err != nil {
		return nil, fmt.Errorf("list artifacts: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanArtifact)
	if err != nil {
		return nil, fmt.Errorf("list artifacts: %w", err)
	}
	return out, nil
}

// Open returns a reader of the artifact's bytes and its description. The
// caller closes the reader.
func (s *Service) Open(ctx context.Context, jobID uuid.UUID, name string) (io.ReadCloser, Artifact, error) {
	if s.bucket == nil {
		return nil, Artifact{}, ErrNoBucket
	}
	var key string
	row := s.pool.QueryRow(ctx, `
		SELECT job_id, name, size_bytes, sha256, created_at, expires_at, object_key FROM ci_svc.artifacts
		WHERE job_id = $1 AND name = $2 AND expires_at > now()`, jobID, name)
	var a Artifact
	err := row.Scan(&a.JobID, &a.Name, &a.Size, &a.SHA256, &a.CreatedAt, &a.ExpiresAt, &key)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, Artifact{}, ErrNotFound
	}
	if err != nil {
		return nil, Artifact{}, fmt.Errorf("find artifact: %w", err)
	}
	r, err := s.bucket.NewReader(ctx, key, nil)
	if gcerrors.Code(err) == gcerrors.NotFound {
		return nil, Artifact{}, ErrNotFound
	}
	if err != nil {
		return nil, Artifact{}, fmt.Errorf("open artifact: %w", err)
	}
	return r, a, nil
}

func scanArtifact(row pgx.CollectableRow) (Artifact, error) {
	var a Artifact
	err := row.Scan(&a.JobID, &a.Name, &a.Size, &a.SHA256, &a.CreatedAt, &a.ExpiresAt)
	return a, err
}

// expireBatch caps one sweep's deletes.
const expireBatch = 500

// Expire deletes up to expireBatch expired artifacts: the bytes first,
// then the row, so a crash in between leaves a row whose bytes are gone,
// which Open reports as NOT_FOUND and the next sweep deletes. It returns
// how many it deleted.
func (s *Service) Expire(ctx context.Context) (int, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, object_key FROM ci_svc.artifacts
		WHERE expires_at <= now() ORDER BY expires_at LIMIT $1`, expireBatch)
	if err != nil {
		return 0, fmt.Errorf("find expired artifacts: %w", err)
	}
	type doomed struct {
		id  uuid.UUID
		key string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (doomed, error) {
		var d doomed
		err := r.Scan(&d.id, &d.key)
		return d, err
	})
	if err != nil {
		return 0, fmt.Errorf("find expired artifacts: %w", err)
	}
	n := 0
	for _, d := range list {
		if s.bucket != nil {
			if err := s.bucket.Delete(ctx, d.key); err != nil && gcerrors.Code(err) != gcerrors.NotFound {
				return n, fmt.Errorf("delete expired artifact: %w", err)
			}
		}
		if _, err := s.pool.Exec(ctx, `DELETE FROM ci_svc.artifacts WHERE id = $1`, d.id); err != nil {
			return n, fmt.Errorf("forget expired artifact: %w", err)
		}
		n++
	}
	return n, nil
}

// RunExpiry calls Expire every interval until ctx ends, going on at once
// while a batch was full.
func (s *Service) RunExpiry(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		for {
			n, err := s.Expire(ctx)
			if err != nil {
				if ctx.Err() == nil {
					s.log.WarnContext(ctx, "expire artifacts", slog.String("err", err.Error()))
				}
				break
			}
			if n > 0 {
				s.log.InfoContext(ctx, "expired artifacts", slog.Int("deleted", n))
			}
			if n < expireBatch {
				break
			}
		}
	}
}
