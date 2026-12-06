package server

import (
	"context"
	"errors"
	"io"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	civ1 "github.com/git2-project/git2-runner/app/gen/go/ci/v1"
	"github.com/git2-project/git2-runner/app/internal/cisvc/apierr"
	"github.com/git2-project/git2-runner/app/internal/cisvc/artifacts"
)

// artifactChunk is the largest piece DownloadArtifact sends, as for logs
// and job sources.
const artifactChunk = 64 << 10

var (
	errNoBucket          = apierr.New(apierr.FailedPrecondition, "ci-svc keeps no artifacts on this instance (no bucket configured, or git2 migration 013 not applied); the job keeps none")
	errArtifactNotFound  = apierr.New(apierr.NotFound, "no such artifact, or it expired")
	errArtifactStorage   = apierr.New(apierr.Unavailable, "could not store the artifact; try again")
	errArtifactNoJobID   = apierr.New(apierr.Invalid, "job_id: required in the first message")
	errArtifactNameEmpty = apierr.New(apierr.Invalid, "name: required")
)

func artifactToProto(a artifacts.Artifact) *civ1.Artifact {
	return &civ1.Artifact{
		JobId:     a.JobID.String(),
		Name:      a.Name,
		SizeBytes: a.Size,
		Sha256:    a.SHA256,
		CreatedAt: timestamppb.New(a.CreatedAt),
		ExpiresAt: timestamppb.New(a.ExpiresAt),
	}
}

// uploadReader reads the data of UploadArtifact's messages, starting with
// what the first message carried.
type uploadReader struct {
	stream grpc.ClientStreamingServer[civ1.UploadArtifactRequest, civ1.UploadArtifactResponse]
	buf    []byte
}

func (r *uploadReader) Read(p []byte) (int, error) {
	for len(r.buf) == 0 {
		msg, err := r.stream.Recv()
		if err != nil {
			return 0, err // io.EOF when the runner closed the stream
		}
		r.buf = msg.GetData()
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

// UploadArtifact stores the artifacts of the runner's running job in the
// bucket.
func (s *runnerServer) UploadArtifact(stream grpc.ClientStreamingServer[civ1.UploadArtifactRequest, civ1.UploadArtifactResponse]) error {
	ctx := stream.Context()
	first, err := stream.Recv()
	if errors.Is(err, io.EOF) {
		return toStatus(ctx, s.d.Log, errArtifactNoJobID)
	}
	if err != nil {
		return err
	}
	if first.GetJobId() == "" {
		return toStatus(ctx, s.d.Log, errArtifactNoJobID)
	}
	id, err := apierr.ParseID("job_id", first.GetJobId())
	if err != nil {
		return toStatus(ctx, s.d.Log, err)
	}
	keep, err := s.d.Pipelines.ArtifactExpiry(ctx, runnerFrom(ctx).ID, id)
	if err != nil {
		return toStatus(ctx, s.d.Log, err)
	}
	if !s.d.Artifacts.Enabled() {
		return toStatus(ctx, s.d.Log, errNoBucket)
	}
	a, err := s.d.Artifacts.Store(ctx, id, keep, &uploadReader{stream: stream, buf: first.GetData()})
	switch {
	case err == nil:
		s.d.Log.InfoContext(ctx, "artifact stored", "job_id", id.String(), "bytes", a.Size)
		return stream.SendAndClose(&civ1.UploadArtifactResponse{Artifact: artifactToProto(a)})
	case errors.Is(err, artifacts.ErrTooLarge):
		return toStatus(ctx, s.d.Log, apierr.New(apierr.ResourceExhausted, err.Error()))
	case ctx.Err() != nil:
		return toStatus(ctx, s.d.Log, context.Cause(ctx))
	}
	s.d.Log.ErrorContext(ctx, "store artifact", "job_id", id.String(), "err", err.Error())
	return toStatus(ctx, s.d.Log, errArtifactStorage)
}

// ListArtifacts lists a job's artifacts that have not expired.
func (s *pipelineServer) ListArtifacts(ctx context.Context, req *civ1.ListArtifactsRequest) (*civ1.ListArtifactsResponse, error) {
	id, err := apierr.ParseID("job_id", req.GetJobId())
	if err != nil {
		return nil, toStatus(ctx, s.d.Log, err)
	}
	if s.d.Artifacts == nil {
		return &civ1.ListArtifactsResponse{}, nil
	}
	list, err := s.d.Artifacts.List(ctx, id)
	if errors.Is(err, artifacts.ErrNoJob) {
		return nil, toStatus(ctx, s.d.Log, apierr.New(apierr.NotFound, "no job has this ID"))
	}
	if err != nil {
		return nil, toStatus(ctx, s.d.Log, err)
	}
	out := &civ1.ListArtifactsResponse{}
	for _, a := range list {
		out.Artifacts = append(out.Artifacts, artifactToProto(a))
	}
	return out, nil
}

// DownloadArtifact streams one artifact's bytes from the bucket.
func (s *pipelineServer) DownloadArtifact(req *civ1.DownloadArtifactRequest, stream grpc.ServerStreamingServer[civ1.DownloadArtifactResponse]) error {
	ctx := stream.Context()
	id, err := apierr.ParseID("job_id", req.GetJobId())
	if err != nil {
		return toStatus(ctx, s.d.Log, err)
	}
	if req.GetName() == "" {
		return toStatus(ctx, s.d.Log, errArtifactNameEmpty)
	}
	if !s.d.Artifacts.Enabled() {
		return toStatus(ctx, s.d.Log, errNoBucket)
	}
	r, _, err := s.d.Artifacts.Open(ctx, id, req.GetName())
	switch {
	case errors.Is(err, artifacts.ErrNoBucket):
		return toStatus(ctx, s.d.Log, errNoBucket)
	case errors.Is(err, artifacts.ErrNotFound):
		return toStatus(ctx, s.d.Log, errArtifactNotFound)
	case err != nil:
		s.d.Log.ErrorContext(ctx, "open artifact", "job_id", id.String(), "err", err.Error())
		return toStatus(ctx, s.d.Log, apierr.New(apierr.Unavailable, "could not read the artifact; try again"))
	}
	defer func() { _ = r.Close() }()
	buf := make([]byte, artifactChunk)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if serr := stream.Send(&civ1.DownloadArtifactResponse{Data: buf[:n]}); serr != nil {
				return serr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			s.d.Log.ErrorContext(ctx, "read artifact", "job_id", id.String(), "err", err.Error())
			return toStatus(ctx, s.d.Log, apierr.New(apierr.Unavailable, "reading the artifact failed after part of it; download it again"))
		}
	}
}
