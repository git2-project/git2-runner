package runner

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	civ1 "github.com/git2-project/git2-runner/app/gen/go/ci/v1"
)

// artifactPiece is the largest piece of an artifact sent in one message.
const artifactPiece = 64 << 10

// artifactCollector keeps the files of a job's workspace that match its
// artifacts.paths, as a gzip-compressed tar in a temporary file. Its
// collect is the job's Spec.Collect.
type artifactCollector struct {
	patterns []string
	max      int64    // largest archive ci-svc accepts; 0 when unknown
	file     *os.File // the archive once collected, rewound; nil before
	files    int      // regular files in it
	tooLarge bool     // collecting stopped at max: nothing to send
}

// errTooLarge stops collecting once the archive passed the limit.
var errTooLarge = errors.New("the artifacts are larger than ci-svc's limit")

// limitWriter passes writes to w until more than max bytes in all were
// written; then it fails with errTooLarge. max 0 means no limit.
type limitWriter struct {
	w      io.Writer
	max, n int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.max > 0 && l.n+int64(len(p)) > l.max {
		return 0, errTooLarge
	}
	n, err := l.w.Write(p)
	l.n += int64(n)
	return n, err
}

func newArtifactCollector(paths []string, maxBytes int64) *artifactCollector {
	c := &artifactCollector{max: maxBytes}
	for _, p := range paths {
		p = path.Clean(strings.TrimPrefix(strings.TrimSpace(p), "./"))
		if p != "" {
			c.patterns = append(c.patterns, p)
		}
	}
	return c
}

// matches reports whether rel, a path relative to the workspace, is kept:
// a pattern matches it or one of its parent directories. A pattern's "*"
// stays within one directory, as in path.Match, and "." keeps everything.
func (c *artifactCollector) matches(rel string) bool {
	for _, p := range c.patterns {
		if p == "." {
			return true
		}
		for q := rel; q != "." && q != "/" && q != ""; q = path.Dir(q) {
			if ok, _ := path.Match(p, q); ok {
				return true
			}
		}
	}
	return false
}

// collect reads the tar of the workspace directory as Docker's copy from a
// container returns it (every entry under "workspace/") and writes the
// matching regular files, directories and symbolic links, with paths
// relative to the workspace. Other entry types are left out.
func (c *artifactCollector) collect(workspace io.Reader) error {
	f, err := os.CreateTemp("", "git2-job-artifacts-*.tar.gz")
	if err != nil {
		return fmt.Errorf("create a temporary file for the artifacts: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			removeSource(f)
		}
	}()
	// The limit counts the compressed archive, as ci-svc does.
	gz := gzip.NewWriter(&limitWriter{w: f, max: c.max})
	tw := tar.NewWriter(gz)
	tooLarge := func(err error) error {
		if errors.Is(err, errTooLarge) {
			c.tooLarge = true
			return nil
		}
		return err
	}
	tr := tar.NewReader(workspace)
	files := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read the workspace: %w", err)
		}
		rel, inside := workspaceRel(h.Name)
		if !inside || !c.matches(rel) {
			continue
		}
		out := &tar.Header{Name: rel, Mode: h.Mode, ModTime: h.ModTime, Format: tar.FormatPAX}
		switch h.Typeflag {
		case tar.TypeReg:
			out.Typeflag, out.Size = tar.TypeReg, h.Size
		case tar.TypeDir:
			out.Typeflag, out.Name = tar.TypeDir, rel+"/"
		case tar.TypeSymlink:
			out.Typeflag, out.Linkname = tar.TypeSymlink, h.Linkname
		default:
			continue
		}
		if err := tw.WriteHeader(out); err != nil {
			return tooLarge(fmt.Errorf("write the artifacts: %w", err))
		}
		if out.Typeflag == tar.TypeReg {
			// Exactly the size the header announced, so a short or long
			// entry is an error rather than a corrupt archive.
			if _, err := io.CopyN(tw, tr, out.Size); err != nil {
				return tooLarge(fmt.Errorf("write the artifacts: %w", err))
			}
			files++
		}
	}
	if err := tw.Close(); err != nil {
		return tooLarge(fmt.Errorf("write the artifacts: %w", err))
	}
	if err := gz.Close(); err != nil {
		return tooLarge(fmt.Errorf("write the artifacts: %w", err))
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind the artifacts: %w", err)
	}
	ok = true
	c.file, c.files = f, files
	return nil
}

// remove deletes the archive, if any.
func (c *artifactCollector) remove() {
	if c.file != nil {
		removeSource(c.file)
		c.file = nil
	}
}

// workspaceRel strips the first element ("workspace") from a name in
// Docker's copy of the workspace directory. The directory itself, and
// anything that would leave it, is not inside.
func workspaceRel(name string) (string, bool) {
	name = path.Clean(strings.TrimPrefix(name, "./"))
	i := strings.IndexByte(name, '/')
	if i < 0 {
		return "", false
	}
	rel := name[i+1:]
	if rel == "" || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return rel, true
}

// uploadArtifacts sends the collected archive with UploadArtifact, asking
// again for a retryable code as for the job's files. It returns a failed
// Result when the job must fail, and nil when it may succeed: also when
// nothing matched, or when ci-svc keeps no artifacts.
func (a *Agent) uploadArtifacts(ctx context.Context, log *slog.Logger, jobID string, c *artifactCollector, out io.Writer) *Result {
	fail := func(format string, args ...any) *Result {
		fmt.Fprintf(out, "\x1b[31;1mERROR: "+format+"\x1b[0m\n", args...)
		return &Result{ExitCode: -1, Failure: civ1.JobFailureReason_JOB_FAILURE_REASON_RUNNER_SYSTEM_FAILURE}
	}
	warn := func(format string, args ...any) {
		fmt.Fprintf(out, "\x1b[33;1mWARNING: "+format+"\x1b[0m\n", args...)
	}
	if c.tooLarge {
		return fail("the artifacts are larger than ci-svc's limit of %s; nothing was uploaded. Keep fewer files in artifacts.paths.", byteSize(c.max))
	}
	if c.file == nil {
		return nil
	}
	if c.files == 0 {
		warn("no file matched artifacts.paths (%s); the job keeps no artifacts.", strings.Join(c.patterns, ", "))
		return nil
	}
	tm := a.timing()
	backoff := tm.backoff
	for attempt := 1; ; attempt++ {
		resp, err := a.sendArtifact(ctx, jobID, c.file)
		code := status.Code(err)
		switch {
		case err == nil:
			fmt.Fprintf(out, "Uploaded %s: %d files, %s.\n", resp.GetArtifact().GetName(), c.files, byteSize(resp.GetArtifact().GetSizeBytes()))
			return nil
		case ctx.Err() != nil:
			return nil // the caller reports the timeout or the cancel
		case code == codes.FailedPrecondition, code == codes.Unimplemented:
			warn("ci-svc keeps no artifacts: %s", status.Convert(err).Message())
			return nil
		case code == codes.ResourceExhausted:
			return fail("the artifacts are too large: %s", status.Convert(err).Message())
		case !retryableSource(code):
			return fail("could not upload the artifacts: %s", status.Convert(err).Message())
		case attempt == sourceAttempts:
			log.Error("upload the job's artifacts", slog.String("err", err.Error()), slog.Int("attempts", attempt))
			return fail("could not upload the artifacts after %d attempts: %s", attempt, status.Convert(err).Message())
		}
		wait := jitter(backoff)
		log.Warn("upload the job's artifacts", slog.String("err", err.Error()), slog.Duration("retry_in", wait))
		sleep(ctx, wait)
		backoff = min(backoff*2, tm.maxBackoff)
	}
}

// sendArtifact sends the whole archive in f once, from its start.
func (a *Agent) sendArtifact(ctx context.Context, jobID string, f *os.File) (*civ1.UploadArtifactResponse, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, status.Error(codes.Internal, "rewind the artifacts: "+err.Error())
	}
	stream, err := a.Client.UploadArtifact(ctx)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, artifactPiece)
	first := true
	for {
		n, rerr := f.Read(buf)
		if n > 0 || first {
			req := &civ1.UploadArtifactRequest{Data: buf[:n]}
			if first {
				req.JobId, first = jobID, false
			}
			if err := stream.Send(req); err != nil {
				// The server ended the stream; its status comes with
				// CloseAndRecv.
				_, err = stream.CloseAndRecv()
				return nil, err
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, status.Error(codes.Internal, "read the artifacts: "+rerr.Error())
		}
	}
	return stream.CloseAndRecv()
}
