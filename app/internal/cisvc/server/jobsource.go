package server

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/grpc"

	civ1 "github.com/git2-project/git2-runner/app/gen/go/ci/v1"
	"github.com/git2-project/git2-runner/app/internal/cisvc/apierr"
	"github.com/git2-project/git2-runner/app/internal/cisvc/source"
)

// errSourceUnavailable is what a runner sees when git-svc failed: retry.
var errSourceUnavailable = apierr.New(apierr.Unavailable, "could not read the commit's files from git-svc; ask again")

// GetJobSource streams a running job's commit from git-svc to its runner.
// The pieces pass through as they come, so ci-svc holds at most one in
// memory. When git-svc's stream fails, this one fails too, and the runner
// discards what it got, as the contract says.
func (s *runnerServer) GetJobSource(req *civ1.GetJobSourceRequest, stream grpc.ServerStreamingServer[civ1.GetJobSourceResponse]) error {
	ctx := stream.Context()
	id, err := apierr.ParseID("job_id", req.GetJobId())
	if err != nil {
		return toStatus(ctx, s.d.Log, err)
	}
	runnerID := runnerFrom(ctx).ID
	repo, sha, err := s.d.Pipelines.JobSource(ctx, runnerID, id)
	if err != nil {
		return toStatus(ctx, s.d.Log, err)
	}
	if s.d.Source == nil {
		return toStatus(ctx, s.d.Log, apierr.New(apierr.Unavailable, "ci-svc cannot read repositories"))
	}
	var sent int64
	err = s.d.Source.Archive(ctx, repo, sha, s.d.SourceMax, func(b []byte) error {
		sent += int64(len(b))
		return stream.Send(&civ1.GetJobSourceResponse{Data: b})
	})
	switch {
	case err == nil:
		s.d.Log.InfoContext(ctx, "job source sent", "job_id", id.String(), "commit_sha", sha, "bytes", sent)
		return nil
	case errors.Is(err, source.ErrArchiveTooLarge):
		s.d.Log.WarnContext(ctx, "job source too large", "job_id", id.String(), "commit_sha", sha, "limit_bytes", s.d.SourceMax)
		return toStatus(ctx, s.d.Log, apierr.New(apierr.ResourceExhausted,
			fmt.Sprintf("the commit's files are larger than ci-svc's limit of %d MiB", s.d.SourceMax>>20)))
	case errors.Is(err, source.ErrNoCommit):
		return toStatus(ctx, s.d.Log, apierr.New(apierr.FailedPrecondition, "the job's commit is no longer in its repository"))
	case errors.Is(err, source.ErrUnavailable):
		return toStatus(ctx, s.d.Log, apierr.New(apierr.Unavailable, "ci-svc cannot read repositories: it has no git-svc address"))
	case ctx.Err() != nil:
		return toStatus(ctx, s.d.Log, context.Cause(ctx))
	}
	s.d.Log.ErrorContext(ctx, "send job source", "job_id", id.String(), "commit_sha", sha, "bytes_sent", sent, "err", err.Error())
	return toStatus(ctx, s.d.Log, errSourceUnavailable)
}
