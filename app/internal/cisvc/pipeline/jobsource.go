package pipeline

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// JobSource returns the repository and the commit of a job runnerID runs,
// whose files the runner asks for before the script starts. It fails like
// AppendLog when the job is not this runner's or already finished. It
// takes no lock and does not extend the lease: heartbeats do.
func (s *Service) JobSource(ctx context.Context, runnerID, jobID uuid.UUID) (uuid.UUID, string, error) {
	var (
		st    JobStatus
		owner uuid.NullUUID
		repo  uuid.UUID
		sha   string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT j.status, j.runner_id, p.repository_id, p.commit_sha
		FROM ci_svc.jobs j JOIN ci_svc.pipelines p ON p.id = j.pipeline_id
		WHERE j.id = $1`, jobID).Scan(&st, &owner, &repo, &sha)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && (!owner.Valid || owner.UUID != runnerID):
		return uuid.Nil, "", errNotRunnersJob
	case err != nil:
		return uuid.Nil, "", fmt.Errorf("read job source: %w", err)
	case st != JobRunning:
		return uuid.Nil, "", errJobFinished
	}
	return repo, sha, nil
}
