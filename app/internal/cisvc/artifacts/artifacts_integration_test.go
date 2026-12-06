package artifacts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"gocloud.dev/blob"
	"gocloud.dev/blob/fileblob"

	"github.com/git2-project/git2-runner/app/internal/cisvc/apierr"
	"github.com/git2-project/git2-runner/app/internal/cisvc/pipeline"
	"github.com/git2-project/git2-runner/app/internal/cisvc/testdb"
)

// buckets returns a fresh directory bucket, and a second view of the same
// directory under the "ci/" prefix, as ci-svc opens it. PrefixedBucket
// takes over the bucket it wraps, so the two are opened separately.
func buckets(t *testing.T) (raw, ci *blob.Bucket) {
	t.Helper()
	dir := t.TempDir()
	open := func() *blob.Bucket {
		b, err := fileblob.OpenBucket(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	raw, ci = open(), blob.PrefixedBucket(open(), "ci/")
	t.Cleanup(func() { _ = raw.Close(); _ = ci.Close() })
	return raw, ci
}

// runningJob writes a runner and a pipeline with one job that the runner
// runs, with spec as the job's spec. They are deleted when the test ends;
// the job's artifacts rows go with it.
func runningJob(t *testing.T, pool *pgxpool.Pool, spec string) (jobID, runnerID uuid.UUID) {
	t.Helper()
	ctx := t.Context()
	runnerID, pipelineID, jobID := uuid.New(), uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO ci_svc.runners (id, name, executor, token_sha256) VALUES ($1, 'artifacts-test', 'docker', $2)`,
		runnerID, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO ci_svc.pipelines (id, repository_id, ref, commit_sha, trigger, idempotency_key, status)
		VALUES ($1, $2, 'refs/heads/main', $3, 'manual', $4, 'running')`,
		pipelineID, uuid.New(), strings.Repeat("a", 40), uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO ci_svc.jobs (id, pipeline_id, stage, stage_index, name, spec, status, runner_id, lease_expires_at, started_at)
		VALUES ($1, $2, 'build', 0, 'build', $3::jsonb, 'running', $4, now() + interval '1 minute', now())`,
		jobID, pipelineID, spec, runnerID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM ci_svc.pipelines WHERE id = $1`, pipelineID)
		_, _ = pool.Exec(ctx, `DELETE FROM ci_svc.runners WHERE id = $1`, runnerID)
	})
	return jobID, runnerID
}

const plainSpec = `{"image":"alpine","script":["true"],"timeout_seconds":60}`

func read(t *testing.T, r io.ReadCloser) string {
	t.Helper()
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestStoreListOpenAndReplace(t *testing.T) {
	for _, mode := range testdb.Modes {
		t.Run(string(mode), func(t *testing.T) {
			pool := testdb.Open(t, mode)
			ctx := t.Context()
			raw, bucket := buckets(t)
			s := NewService(pool, bucket, 1<<20, slog.New(slog.DiscardHandler))
			job, _ := runningJob(t, pool, plainSpec)

			a, err := s.Store(ctx, job, time.Hour, strings.NewReader("first"))
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte("first"))
			if a.Name != Name || a.Size != 5 || a.SHA256 != hex.EncodeToString(sum[:]) {
				t.Errorf("stored %+v, want %s, 5 bytes, sha256 of the bytes", a, Name)
			}
			if d := a.ExpiresAt.Sub(a.CreatedAt); d < 59*time.Minute || d > 61*time.Minute {
				t.Errorf("kept for %v, want 1h", d)
			}
			// The bytes are under ci/, at the key the row names.
			if ok, err := raw.Exists(ctx, "ci/artifacts/"+job.String()+"/"+Name); err != nil || !ok {
				t.Errorf("no object at ci/artifacts/<job>/%s: %v", Name, err)
			}

			// A second upload of the same job replaces the first.
			if _, err := s.Store(ctx, job, time.Hour, strings.NewReader("second")); err != nil {
				t.Fatal(err)
			}
			list, err := s.List(ctx, job)
			if err != nil {
				t.Fatal(err)
			}
			if len(list) != 1 || list[0].Size != 6 {
				t.Fatalf("listed %+v, want one artifact of 6 bytes", list)
			}
			r, got, err := s.Open(ctx, job, Name)
			if err != nil {
				t.Fatal(err)
			}
			if body := read(t, r); body != "second" || got.Size != 6 {
				t.Errorf("opened %q (%d bytes), want the second upload", body, got.Size)
			}
		})
	}
}

func TestStoreRefusesTooLargeAndKeepsNothing(t *testing.T) {
	pool := testdb.Open(t, testdb.Direct)
	ctx := t.Context()
	raw, bucket := buckets(t)
	s := NewService(pool, bucket, 4, slog.New(slog.DiscardHandler))
	job, _ := runningJob(t, pool, plainSpec)

	if _, err := s.Store(ctx, job, time.Hour, strings.NewReader("12345")); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	if list, err := s.List(ctx, job); err != nil || len(list) != 0 {
		t.Errorf("listed %v, %v; want nothing", list, err)
	}
	if ok, err := raw.Exists(ctx, "ci/artifacts/"+job.String()+"/"+Name); err != nil || ok {
		t.Errorf("the refused upload left an object in the bucket (%v)", err)
	}
	// Exactly the limit is fine.
	if _, err := s.Store(ctx, job, time.Hour, strings.NewReader("1234")); err != nil {
		t.Errorf("4 bytes with a 4-byte limit: %v", err)
	}
}

func TestExpireDeletesBytesAndRow(t *testing.T) {
	pool := testdb.Open(t, testdb.Direct)
	ctx := t.Context()
	raw, bucket := buckets(t)
	s := NewService(pool, bucket, 1<<20, slog.New(slog.DiscardHandler))
	job, _ := runningJob(t, pool, plainSpec)
	keep, _ := runningJob(t, pool, plainSpec)

	if _, err := s.Store(ctx, job, -time.Hour, strings.NewReader("old")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store(ctx, keep, time.Hour, strings.NewReader("new")); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.List(ctx, job); len(list) != 0 {
		t.Errorf("an expired artifact is listed: %+v", list)
	}
	if _, _, err := s.Open(ctx, job, Name); !errors.Is(err, ErrNotFound) {
		t.Errorf("open expired: err = %v, want ErrNotFound", err)
	}
	if _, err := s.Expire(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, err := raw.Exists(ctx, "ci/artifacts/"+job.String()+"/"+Name); err != nil || ok {
		t.Errorf("the expired artifact's bytes are still in the bucket (%v)", err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM ci_svc.artifacts WHERE job_id = $1`, job).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("expired rows left: %d, %v", rows, err)
	}
	if list, _ := s.List(ctx, keep); len(list) != 1 {
		t.Error("Expire deleted an artifact that has not expired")
	}
}

func TestOpenWhenTheBytesAreGone(t *testing.T) {
	pool := testdb.Open(t, testdb.Direct)
	ctx := t.Context()
	raw, bucket := buckets(t)
	s := NewService(pool, bucket, 1<<20, slog.New(slog.DiscardHandler))
	job, _ := runningJob(t, pool, plainSpec)
	if _, err := s.Store(ctx, job, time.Hour, strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	// As after a restore of the database onto a bucket without the object.
	if err := raw.Delete(ctx, "ci/artifacts/"+job.String()+"/"+Name); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Open(ctx, job, Name); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestWithoutABucketAndForUnknownJobs(t *testing.T) {
	pool := testdb.Open(t, testdb.Direct)
	ctx := t.Context()
	s := NewService(pool, nil, 1<<20, slog.New(slog.DiscardHandler))
	job, _ := runningJob(t, pool, plainSpec)
	if s.Enabled() {
		t.Error("enabled without a bucket")
	}
	if _, err := s.Store(ctx, job, time.Hour, strings.NewReader("x")); !errors.Is(err, ErrNoBucket) {
		t.Errorf("store: err = %v, want ErrNoBucket", err)
	}
	if _, _, err := s.Open(ctx, job, Name); !errors.Is(err, ErrNoBucket) {
		t.Errorf("open: err = %v, want ErrNoBucket", err)
	}
	if list, err := s.List(ctx, job); err != nil || len(list) != 0 {
		t.Errorf("list: %v, %v; want nothing", list, err)
	}
	if _, err := s.List(ctx, uuid.New()); !errors.Is(err, ErrNoJob) {
		t.Errorf("list of an unknown job: err = %v, want ErrNoJob", err)
	}
}

func TestArtifactExpiry(t *testing.T) {
	pool := testdb.Open(t, testdb.Direct)
	ctx := t.Context()
	p := pipeline.NewService(pool, nil, nil, nil, slog.New(slog.DiscardHandler), pipeline.DefaultOptions())

	job, runner := runningJob(t, pool, `{"image":"alpine","script":["true"],"timeout_seconds":60,"artifacts":{"paths":["bin/"],"expire_in_seconds":3600}}`)
	if d, err := p.ArtifactExpiry(ctx, runner, job); err != nil || d != time.Hour {
		t.Errorf("expire_in 1h: got %v, %v", d, err)
	}
	plain, plainRunner := runningJob(t, pool, plainSpec)
	if d, err := p.ArtifactExpiry(ctx, plainRunner, plain); err != nil || d != 30*24*time.Hour {
		t.Errorf("no expire_in: got %v, %v; want the 30-day default", d, err)
	}
	var e *apierr.Error
	if _, err := p.ArtifactExpiry(ctx, plainRunner, job); !errors.As(err, &e) || e.Kind != apierr.NotFound {
		t.Errorf("another runner's job: err = %v, want NOT_FOUND", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ci_svc.jobs SET status = 'success', finished_at = now() WHERE id = $1`, job); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ArtifactExpiry(ctx, runner, job); !errors.As(err, &e) || e.Kind != apierr.FailedPrecondition {
		t.Errorf("finished job: err = %v, want FAILED_PRECONDITION", err)
	}
}
