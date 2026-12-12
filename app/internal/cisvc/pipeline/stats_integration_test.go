package pipeline

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/git2-project/git2-runner/app/internal/cisvc/testdb"
)

// Other tests write to the same database at the same time, so this test
// checks only what its own rows guarantee: they are counted, and the
// numbers are consistent.
func TestStats(t *testing.T) {
	for _, mode := range testdb.Modes {
		t.Run(string(mode), func(t *testing.T) {
			pool := testdb.Open(t, mode)
			ctx := t.Context()
			s := &Service{pool: pool}

			pipelineID := uuid.New()
			if _, err := pool.Exec(ctx, `
				INSERT INTO ci_svc.pipelines (id, repository_id, ref, commit_sha, trigger, idempotency_key, status)
				VALUES ($1, $2, 'refs/heads/main', $3, 'push', $4, 'failed')`,
				pipelineID, uuid.New(), strings.Repeat("b", 40), uuid.NewString()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_, _ = pool.Exec(context.Background(), `DELETE FROM ci_svc.pipelines WHERE id = $1`, pipelineID)
			})
			// A job that ran 3 s after waiting 2 s, one lost after 30 s, and
			// one skipped without starting.
			if _, err := pool.Exec(ctx, `
				INSERT INTO ci_svc.jobs (id, pipeline_id, stage, stage_index, name, spec, status, failure_reason,
					queued_at, started_at, finished_at)
				VALUES
				($2, $1, 'build', 0, 'a', '{}'::jsonb, 'success', '',
					now() - interval '40 seconds', now() - interval '38 seconds', now() - interval '35 seconds'),
				($3, $1, 'build', 0, 'b', '{}'::jsonb, 'failed', 'runner_lost',
					now() - interval '40 seconds', now() - interval '38 seconds', now() - interval '8 seconds'),
				($4, $1, 'test', 1, 'c', '{}'::jsonb, 'skipped', '', NULL, NULL, now())`,
				pipelineID, uuid.New(), uuid.New(), uuid.New()); err != nil {
				t.Fatal(err)
			}

			st, err := s.Stats(ctx, 90e9)
			if err != nil {
				t.Fatal(err)
			}
			if st.Pipelines["failed"] < 1 {
				t.Errorf("failed pipelines = %d, want at least ours", st.Pipelines["failed"])
			}
			if st.JobsFinished[FinishedKey{Status: JobSuccess}] < 1 ||
				st.JobsFinished[FinishedKey{Status: "failed", Reason: ReasonRunnerLost}] < 1 ||
				st.JobsFinished[FinishedKey{Status: "skipped"}] < 1 {
				t.Errorf("finished jobs = %v, want ours in it", st.JobsFinished)
			}
			for name, h := range map[string]Histogram{"duration": st.JobDuration, "wait": st.QueueWait} {
				if h.Count < 2 || len(h.Buckets) != len(h.Bounds) {
					t.Errorf("%s: %+v, want at least our two jobs", name, h)
					continue
				}
				for i := range h.Buckets {
					if (i > 0 && h.Buckets[i] < h.Buckets[i-1]) || h.Buckets[i] > h.Count {
						t.Errorf("%s: buckets %v of %d are not cumulative", name, h.Buckets, h.Count)
						break
					}
				}
			}
			// Our 3 s job is in the 5 s bucket, our 30 s one in the 30 s one;
			// both waited 2 s.
			if st.JobDuration.Buckets[0] < 1 || st.JobDuration.Buckets[2] < 2 || st.JobDuration.Sum < 33 {
				t.Errorf("duration %+v, want ours counted", st.JobDuration)
			}
			if st.QueueWait.Buckets[1] < 2 {
				t.Errorf("wait %+v, want ours in the 2 s bucket", st.QueueWait)
			}
			if st.InboxPending < 0 || st.OutboxPending < 0 {
				t.Errorf("events %d %d", st.InboxPending, st.OutboxPending)
			}
		})
	}
}
