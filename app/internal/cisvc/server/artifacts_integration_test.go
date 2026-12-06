package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"

	civ1 "github.com/git2-project/git2-runner/app/gen/go/ci/v1"
)

const jobWithArtifacts = `
build:
  image: alpine:3.20
  tags: [TAG]
  script: [make]
  artifacts:
    paths: [bin/, "*.xml"]
    expire_in: 2d
`

// upload sends data with UploadArtifact in pieces of piece bytes.
func (e *env) upload(ctx context.Context, jobID string, data []byte, piece int) (*civ1.UploadArtifactResponse, error) {
	stream, err := e.rs.UploadArtifact(ctx)
	if err != nil {
		return nil, err
	}
	first := true
	for first || len(data) > 0 {
		n := min(piece, len(data))
		req := &civ1.UploadArtifactRequest{Data: data[:n]}
		if first {
			req.JobId, first = jobID, false
		}
		data = data[n:]
		if err := stream.Send(req); err != nil {
			break // the status comes with CloseAndRecv
		}
	}
	return stream.CloseAndRecv()
}

// download reads a whole DownloadArtifact stream.
func (e *env) download(ctx context.Context, jobID, name string) ([]byte, error) {
	stream, err := e.ps.DownloadArtifact(ctx, &civ1.DownloadArtifactRequest{JobId: jobID, Name: name})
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
			return nil, err
		}
		if len(msg.GetData()) > 64<<10 {
			return nil, errors.New("a piece larger than 64 KiB")
		}
		buf.Write(msg.GetData())
	}
}

func TestArtifacts(t *testing.T) {
	forEachMode(t, func(t *testing.T, e *env) {
		repo := e.newRepo(t, jobWithArtifacts)
		e.trigger(t, repo)
		ctx, _ := e.newRunner(t)
		other, _ := e.newRunner(t)
		job := e.requestJob(ctx, t)
		if got := job.GetArtifactPaths(); len(got) != 2 || got[0] != "bin/" || got[1] != "*.xml" {
			t.Fatalf("assignment artifact_paths = %q, want [bin/ *.xml]", got)
		}
		if got := job.GetArtifactMaxBytes(); got != testArtifactMax {
			t.Errorf("assignment artifact_max_bytes = %d, want ci-svc's limit %d", got, testArtifactMax)
		}
		id := job.GetJobId()

		archive := bytes.Repeat([]byte("gz!"), 70<<10) // 210 KiB: several pieces
		resp, err := e.upload(ctx, id, archive, 64<<10)
		if err != nil {
			t.Fatalf("UploadArtifact: %v", err)
		}
		sum := sha256.Sum256(archive)
		a := resp.GetArtifact()
		if a.GetName() != "artifacts.tar.gz" || a.GetSizeBytes() != int64(len(archive)) || a.GetSha256() != hex.EncodeToString(sum[:]) {
			t.Errorf("stored %v, want artifacts.tar.gz with the archive's size and sha256", a)
		}
		if d := a.GetExpiresAt().AsTime().Sub(a.GetCreatedAt().AsTime()); d < 47*time.Hour || d > 49*time.Hour {
			t.Errorf("kept for %v, want expire_in 2d", d)
		}

		list, err := e.ps.ListArtifacts(t.Context(), &civ1.ListArtifactsRequest{JobId: id})
		if err != nil || len(list.GetArtifacts()) != 1 {
			t.Fatalf("ListArtifacts: %v, %v; want one", list, err)
		}
		got, err := e.download(t.Context(), id, "artifacts.tar.gz")
		if err != nil || !bytes.Equal(got, archive) {
			t.Fatalf("DownloadArtifact: %d bytes, %v; want the %d uploaded", len(got), err, len(archive))
		}

		_, err = e.upload(other, id, []byte("x"), 1)
		wantCode(t, "UploadArtifact by another runner", err, codes.NotFound)
		_, err = e.upload(ctx, "", []byte("x"), 1)
		wantCode(t, "UploadArtifact without job_id", err, codes.InvalidArgument)
		_, err = e.upload(ctx, id, make([]byte, testArtifactMax+1), 64<<10)
		wantCode(t, "UploadArtifact over the limit", err, codes.ResourceExhausted)
		// The refused upload left the stored artifact as it was.
		if got, err := e.download(t.Context(), id, "artifacts.tar.gz"); err != nil || !bytes.Equal(got, archive) {
			t.Errorf("after a refused upload: %d bytes, %v; want the earlier artifact", len(got), err)
		}

		_, err = e.download(t.Context(), id, "other.zip")
		wantCode(t, "DownloadArtifact of an unknown name", err, codes.NotFound)
		_, err = e.download(t.Context(), id, "")
		wantCode(t, "DownloadArtifact without a name", err, codes.InvalidArgument)
		_, err = e.ps.ListArtifacts(t.Context(), &civ1.ListArtifactsRequest{JobId: uuid.NewString()})
		wantCode(t, "ListArtifacts of an unknown job", err, codes.NotFound)
		_, err = e.ps.ListArtifacts(t.Context(), &civ1.ListArtifactsRequest{JobId: "nope"})
		wantCode(t, "ListArtifacts with a bad ID", err, codes.InvalidArgument)

		e.finish(ctx, t, id, civ1.JobStatus_JOB_STATUS_SUCCESS, 0, civ1.JobFailureReason_JOB_FAILURE_REASON_UNSPECIFIED)
		_, err = e.upload(ctx, id, []byte("late"), 4)
		wantCode(t, "UploadArtifact after the job finished", err, codes.FailedPrecondition)
		if got, err := e.download(t.Context(), id, "artifacts.tar.gz"); err != nil || !bytes.Equal(got, archive) {
			t.Errorf("after the job finished: %d bytes, %v; the artifact stays downloadable", len(got), err)
		}
	})
}
