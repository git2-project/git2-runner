package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/git2-project/git2-runner/app/internal/ciyaml"
)

// ArtifactExpiry returns how long the artifacts of a job runnerID runs are
// kept: artifacts.expire_in from its .git2-ci.yml, or the default. It
// fails like JobSource when the job is not this runner's or has already
// finished, so a runner can store artifacts only for its running job.
func (s *Service) ArtifactExpiry(ctx context.Context, runnerID, jobID uuid.UUID) (time.Duration, error) {
	var (
		st    JobStatus
		owner uuid.NullUUID
		spec  string
	)
	err := s.pool.QueryRow(ctx, `SELECT status, runner_id, spec::text FROM ci_svc.jobs WHERE id = $1`, jobID).
		Scan(&st, &owner, &spec)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && (!owner.Valid || owner.UUID != runnerID):
		return 0, errNotRunnersJob
	case err != nil:
		return 0, fmt.Errorf("read job for artifacts: %w", err)
	case st != JobRunning:
		return 0, errJobFinished
	}
	var sp Spec
	if err := json.Unmarshal([]byte(spec), &sp); err != nil {
		return 0, fmt.Errorf("decode job spec: %w", err)
	}
	if sp.Artifacts != nil && sp.Artifacts.ExpireInSeconds > 0 {
		return time.Duration(sp.Artifacts.ExpireInSeconds) * time.Second, nil
	}
	return ciyaml.DefaultExpireIn, nil
}
