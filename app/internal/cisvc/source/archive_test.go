package source

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	gitv1 "github.com/git2-project/git2-codeplane/gen/go/git/v1"
)

// fakeArchives is git-svc's CommitService with a programmable GetArchive:
// it sends msgs, then ends the stream with end.
type fakeArchives struct {
	gitv1.UnimplementedCommitServiceServer
	msgs []*gitv1.GetArchiveResponse
	end  error

	mu  sync.Mutex
	got *gitv1.GetArchiveRequest
}

func (f *fakeArchives) GetArchive(in *gitv1.GetArchiveRequest, stream grpc.ServerStreamingServer[gitv1.GetArchiveResponse]) error {
	f.mu.Lock()
	f.got = in
	f.mu.Unlock()
	for _, m := range f.msgs {
		if err := stream.Send(m); err != nil {
			return err
		}
	}
	return f.end
}

func TestGitSvcArchive(t *testing.T) {
	const sha = "9fceb02d0ae598e95dc970b74767f19372d61af8"
	head := &gitv1.GetArchiveResponse{CommitSha: sha}
	piece := func(s string) *gitv1.GetArchiveResponse { return &gitv1.GetArchiveResponse{Data: []byte(s)} }

	for _, tc := range []struct {
		name  string
		msgs  []*gitv1.GetArchiveResponse
		end   error
		limit int64
		want  string // what was sent, in order
		err   error  // a sentinel, or nil
		fails bool   // some other error
	}{
		{name: "whole archive", msgs: []*gitv1.GetArchiveResponse{head, piece("tar "), piece("bytes")}, want: "tar bytes"},
		{name: "upper-case SHA from git-svc", msgs: []*gitv1.GetArchiveResponse{{CommitSha: strings.ToUpper(sha)}, piece("x")}, want: "x"},
		{name: "data in the first message", msgs: []*gitv1.GetArchiveResponse{{CommitSha: sha, Data: []byte("early")}, piece("+late")}, want: "early+late"},
		{name: "exactly the limit", msgs: []*gitv1.GetArchiveResponse{head, piece("12345")}, limit: 5, want: "12345"},
		{name: "over the limit", msgs: []*gitv1.GetArchiveResponse{head, piece("123"), piece("456")}, limit: 5, want: "123", err: ErrArchiveTooLarge},
		{name: "repository or commit gone", end: status.Error(codes.NotFound, "ref not found"), err: ErrNoCommit},
		{name: "another commit", msgs: []*gitv1.GetArchiveResponse{{CommitSha: strings.Repeat("a", 40)}, piece("x")}, fails: true},
		{name: "no first message", fails: true},
		// A tar cut between two files still reads as whole: only a clean
		// end counts.
		{name: "cut midway", msgs: []*gitv1.GetArchiveResponse{head, piece("half")}, end: status.Error(codes.Internal, "git archive died"), want: "half", fails: true},
		{name: "git-svc unavailable", end: status.Error(codes.Unavailable, "connection refused"), fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeArchives{msgs: tc.msgs, end: tc.end}
			limit := tc.limit
			if limit == 0 {
				limit = 1 << 20
			}
			repo := uuid.New()
			var sent bytes.Buffer
			err := GitSvc{Client: dialFake(t, f)}.Archive(context.Background(), repo, sha, limit, func(b []byte) error {
				sent.Write(b)
				return nil
			})

			f.mu.Lock()
			req := f.got
			f.mu.Unlock()
			if req.GetRepositoryId() != repo.String() || req.GetRef() != sha {
				t.Errorf("asked git-svc for %v, want the repository at the commit SHA", req)
			}
			switch {
			case tc.err != nil:
				if !errors.Is(err, tc.err) {
					t.Errorf("err = %v, want %v", err, tc.err)
				}
			case tc.fails:
				if err == nil || errors.Is(err, ErrNoCommit) || errors.Is(err, ErrArchiveTooLarge) {
					t.Errorf("err = %v, want a retryable error", err)
				}
			case err != nil:
				t.Errorf("err = %v", err)
			}
			if sent.String() != tc.want {
				t.Errorf("sent %q, want %q", sent.String(), tc.want)
			}
		})
	}
}

func TestGitSvcArchiveSendFails(t *testing.T) {
	const sha = "9fceb02d0ae598e95dc970b74767f19372d61af8"
	f := &fakeArchives{msgs: []*gitv1.GetArchiveResponse{{CommitSha: sha}, {Data: []byte("x")}}}
	gone := errors.New("the runner went away")
	err := GitSvc{Client: dialFake(t, f)}.Archive(context.Background(), uuid.New(), sha, 1<<20, func([]byte) error { return gone })
	if !errors.Is(err, gone) {
		t.Errorf("err = %v, want the send error", err)
	}
}

func TestDirArchive(t *testing.T) {
	root := t.TempDir()
	repo := uuid.New()
	dir := filepath.Join(root, repo.String())
	must(t, os.MkdirAll(filepath.Join(dir, "src"), 0o750))
	must(t, os.WriteFile(filepath.Join(dir, ".git2-ci.yml"), []byte("build: {}\n"), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, "src", "main.go"), bytes.Repeat([]byte("x"), 3*archiveChunk), 0o600))
	if runtime.GOOS != "windows" {
		must(t, os.Symlink("src/main.go", filepath.Join(dir, "link")))
	}

	var pieces int
	var buf bytes.Buffer
	err := Dir{Root: root}.Archive(context.Background(), repo, "ignored", 1<<20, func(b []byte) error {
		if len(b) > archiveChunk {
			t.Errorf("a piece of %d bytes, want at most %d", len(b), archiveChunk)
		}
		pieces++
		buf.Write(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if pieces < 3 {
		t.Errorf("%d pieces, want the archive in several", pieces)
	}
	got := map[string]string{}
	tr := tar.NewReader(&buf)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got[h.Name] = string(h.Typeflag) + h.Linkname
	}
	want := map[string]string{".git2-ci.yml": "0", "src/": "5", "src/main.go": "0"}
	if runtime.GOOS != "windows" {
		want["link"] = "2src/main.go"
	}
	if !equalMaps(got, want) {
		t.Errorf("entries %v, want %v", keys(got), keys(want))
	}

	if err := (Dir{Root: root}).Archive(context.Background(), repo, "", 100, func([]byte) error { return nil }); !errors.Is(err, ErrArchiveTooLarge) {
		t.Errorf("over the limit: err = %v, want ErrArchiveTooLarge", err)
	}
	if err := (Dir{Root: root}).Archive(context.Background(), uuid.New(), "", 1<<20, func([]byte) error { return nil }); !errors.Is(err, ErrNoCommit) {
		t.Errorf("unknown repository: err = %v, want ErrNoCommit", err)
	}
}

func TestStaticAndUnavailableArchive(t *testing.T) {
	var got []byte
	if err := (Static{Tar: []byte("tar")}).Archive(context.Background(), uuid.New(), "", 10, func(b []byte) error {
		got = append(got, b...)
		return nil
	}); err != nil || string(got) != "tar" {
		t.Errorf("Static: sent %q, %v", got, err)
	}
	if err := (Static{}).Archive(context.Background(), uuid.New(), "", 10, nil); !errors.Is(err, ErrNoCommit) {
		t.Errorf("Static without an archive: err = %v, want ErrNoCommit", err)
	}
	if err := (Unavailable{}).Archive(context.Background(), uuid.New(), "", 10, nil); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Unavailable: err = %v, want ErrUnavailable", err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func equalMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func keys(m map[string]string) []string {
	var ks []string
	for k, v := range m {
		ks = append(ks, k+"="+v)
	}
	sort.Strings(ks)
	return ks
}
