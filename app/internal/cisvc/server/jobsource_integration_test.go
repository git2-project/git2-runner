package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	civ1 "github.com/git2-project/git2-runner/app/gen/go/ci/v1"
)

const oneJob = `
build:
  image: alpine:3.20
  tags: [TAG]
  script: [make]
`

// jobSource reads a whole GetJobSource stream: the bytes, and the error
// that ended it (nil for a clean end).
func (e *env) jobSource(ctx context.Context, jobID string) ([]byte, error) {
	stream, err := e.rs.GetJobSource(ctx, &civ1.GetJobSourceRequest{JobId: jobID})
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return buf.Bytes(), nil
		}
		if err != nil {
			return buf.Bytes(), err
		}
		if len(msg.GetData()) > 64<<10 {
			return nil, errors.New("a piece larger than 64 KiB")
		}
		buf.Write(msg.GetData())
	}
}

func TestGetJobSource(t *testing.T) {
	forEachMode(t, func(t *testing.T, e *env) {
		repo := e.newRepo(t, oneJob)
		archive := bytes.Repeat([]byte("tar!"), 40<<10) // 160 KiB: several pieces
		e.src.setArchive(repo, archive)
		p := e.trigger(t, repo)
		ctx, _ := e.newRunner(t)
		other, _ := e.newRunner(t)
		job := e.requestJob(ctx, t)

		got, err := e.jobSource(ctx, job.GetJobId())
		if err != nil || !bytes.Equal(got, archive) {
			t.Fatalf("GetJobSource: %d bytes, %v; want the whole archive of %d bytes", len(got), err, len(archive))
		}
		e.src.mu.Lock()
		archivedAt := e.src.archived[repo]
		e.src.mu.Unlock()
		if archivedAt != p.GetCommitSha() {
			t.Errorf("archived the commit %q, want the pipeline's %q", archivedAt, p.GetCommitSha())
		}

		_, err = e.jobSource(other, job.GetJobId())
		wantCode(t, "GetJobSource by another runner", err, codes.NotFound)
		_, err = e.jobSource(ctx, uuid.NewString())
		wantCode(t, "GetJobSource of an unknown job", err, codes.NotFound)
		_, err = e.jobSource(ctx, "not-a-uuid")
		wantCode(t, "GetJobSource with a bad ID", err, codes.InvalidArgument)
		_, err = e.jobSource(metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer g2r_wrong"), job.GetJobId())
		wantCode(t, "GetJobSource with a wrong token", err, codes.Unauthenticated)
		_, err = e.jobSource(t.Context(), job.GetJobId())
		wantCode(t, "GetJobSource without a token", err, codes.Unauthenticated)

		e.src.setArchive(repo, make([]byte, testSourceMax+1))
		_, err = e.jobSource(ctx, job.GetJobId())
		wantCode(t, "GetJobSource over the limit", err, codes.ResourceExhausted)
		if want := "the commit's files are larger than ci-svc's limit of 0 MiB"; status.Convert(err).Message() != want {
			t.Errorf("message %q, want %q", status.Convert(err).Message(), want)
		}

		e.src.setArchive(repo, nil) // the commit is gone
		_, err = e.jobSource(ctx, job.GetJobId())
		wantCode(t, "GetJobSource of a vanished commit", err, codes.FailedPrecondition)

		e.finish(ctx, t, job.GetJobId(), civ1.JobStatus_JOB_STATUS_SUCCESS, 0, civ1.JobFailureReason_JOB_FAILURE_REASON_UNSPECIFIED)
		_, err = e.jobSource(ctx, job.GetJobId())
		wantCode(t, "GetJobSource of a finished job", err, codes.FailedPrecondition)
	})
}
