package source

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	gitv1 "github.com/git2-project/git2-codeplane/gen/go/git/v1"
)

// DefaultArchiveTimeout bounds one GetArchive call to git-svc. git-svc
// gives git archive 10 minutes too.
const DefaultArchiveTimeout = 10 * time.Minute

// ErrArchiveTooLarge means the commit's archive is larger than the limit
// passed to Archive.
var ErrArchiveTooLarge = errors.New("the commit's files are larger than the source limit")

// ErrNoCommit means the repository or the commit is not in git-svc (any
// more), for example after a force push and garbage collection.
var ErrNoCommit = errors.New("the commit is not in its repository")

// Archiver streams the files of a commit as a tar archive, for a job's
// workspace (ADR 0004, assumption A-04). send must not keep the slice it
// gets after it returns.
type Archiver interface {
	// Archive calls send with each piece of the tar archive of commitSHA,
	// in order. The archive is complete only when Archive returns nil: a
	// tar cut between two files still reads as a whole archive, so a
	// caller discards what it was sent when Archive fails.
	//
	// It fails with ErrArchiveTooLarge once more than limit bytes came,
	// with ErrNoCommit when there is no such commit, with ErrUnavailable
	// when there is no git-svc, and with the error of send when send fails.
	// Any other error means "retry later".
	Archive(ctx context.Context, repositoryID uuid.UUID, commitSHA string, limit int64, send func([]byte) error) error
}

// Archive implements Archiver.
func (Unavailable) Archive(context.Context, uuid.UUID, string, int64, func([]byte) error) error {
	return ErrUnavailable
}

// Archive implements Archiver with git-svc's CommitService.GetArchive
// (git2-codeplane v0.4.0, ADR 0016). It checks that git-svc archived the
// commit it was asked for.
func (g GitSvc) Archive(ctx context.Context, repositoryID uuid.UUID, commitSHA string, limit int64, send func([]byte) error) error {
	ctx, cancel := context.WithTimeout(ctx, DefaultArchiveTimeout)
	defer cancel()

	stream, err := g.Client.GetArchive(ctx, &gitv1.GetArchiveRequest{
		RepositoryId: repositoryID.String(),
		Ref:          commitSHA,
	})
	if err != nil {
		return archiveError(err)
	}
	first, err := stream.Recv()
	if errors.Is(err, io.EOF) {
		return errors.New("git-svc GetArchive: the stream ended before the first message")
	}
	if err != nil {
		return archiveError(err)
	}
	if got := first.GetCommitSha(); !strings.EqualFold(got, commitSHA) {
		return fmt.Errorf("git-svc GetArchive: archived commit %q, not %q", got, commitSHA)
	}
	var n int64
	msg := first
	for {
		if data := msg.GetData(); len(data) > 0 {
			n += int64(len(data))
			if n > limit {
				return ErrArchiveTooLarge
			}
			if err := send(data); err != nil {
				return err
			}
		}
		msg, err = stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return archiveError(err)
		}
	}
}

// archiveError maps a GetArchive error. NOT_FOUND means the repository or
// the commit is gone; INVALID_ARGUMENT cannot happen for a parsed ID and a
// full SHA, so it is a fault like any other.
func archiveError(err error) error {
	if status.Code(err) == codes.NotFound {
		return ErrNoCommit
	}
	return fmt.Errorf("git-svc GetArchive: %w", err)
}

// archiveChunk is the size of the pieces the development sources send,
// git-svc's own size.
const archiveChunk = 64 << 10

// Archive implements Archiver for development: it sends a tar of the
// directory <Root>/<repository_id>/ (the one holding .git2-ci.yml), with
// regular files, directories and symlinks, and ignores the commit. A
// missing directory is ErrNoCommit.
func (d Dir) Archive(ctx context.Context, repositoryID uuid.UUID, _ string, limit int64, send func([]byte) error) error {
	root := filepath.Join(d.Root, repositoryID.String())
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		return ErrNoCommit
	}
	// Files are opened through root, so a symlink swapped in during the
	// walk cannot lead outside it.
	rt, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("open %s: %w", root, err)
	}
	defer func() { _ = rt.Close() }()
	w := &chunkWriter{limit: limit, send: send}
	tw := tar.NewWriter(w)
	err = filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." {
			return err
		}
		fi, err := e.Info()
		if err != nil {
			return err
		}
		link := ""
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			if link, err = os.Readlink(path); err != nil {
				return err
			}
		case !fi.Mode().IsRegular() && !fi.IsDir():
			return nil // sockets, devices: not in a repository
		}
		h, err := tar.FileInfoHeader(fi, link)
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		if fi.IsDir() {
			h.Name += "/"
		}
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "root", "root"
		// git archive's modes (-c tar.umask=022): 0755 for directories
		// and executables, 0644 for other files.
		switch {
		case fi.IsDir() || fi.Mode()&0o111 != 0:
			h.Mode = 0o755
		case fi.Mode().IsRegular():
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return nil
		}
		f, err := rt.Open(rel)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		_, err = io.Copy(tw, f)
		return err
	})
	if err == nil {
		err = tw.Close()
	}
	if err == nil {
		err = w.flush()
	}
	return err
}

// Archive implements Archiver for tests: it sends s.Tar, or fails with
// ErrNoCommit when that is nil.
func (s Static) Archive(_ context.Context, _ uuid.UUID, _ string, limit int64, send func([]byte) error) error {
	if s.Tar == nil {
		return ErrNoCommit
	}
	w := &chunkWriter{limit: limit, send: send}
	if _, err := w.Write(s.Tar); err != nil {
		return err
	}
	return w.flush()
}

// chunkWriter sends what is written to it in pieces of archiveChunk bytes,
// and fails with ErrArchiveTooLarge past limit.
type chunkWriter struct {
	limit int64
	send  func([]byte) error
	buf   []byte
	n     int64
}

func (w *chunkWriter) Write(p []byte) (int, error) {
	w.n += int64(len(p))
	if w.n > w.limit {
		return 0, ErrArchiveTooLarge
	}
	w.buf = append(w.buf, p...)
	for len(w.buf) >= archiveChunk {
		if err := w.send(w.buf[:archiveChunk:archiveChunk]); err != nil {
			return 0, err
		}
		w.buf = w.buf[archiveChunk:]
	}
	return len(p), nil
}

func (w *chunkWriter) flush() error {
	if len(w.buf) == 0 {
		return nil
	}
	err := w.send(w.buf)
	w.buf = nil
	return err
}
