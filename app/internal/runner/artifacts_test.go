package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestArtifactPathsMatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		patterns []string
		rel      string
		want     bool
	}{
		{[]string{"bin/"}, "bin/app", true},
		{[]string{"bin"}, "bin/sub/app", true},
		{[]string{"./bin/"}, "bin/app", true},
		{[]string{"bin/"}, "binary", false},
		{[]string{"dist/*.tar.gz"}, "dist/app.tar.gz", true},
		{[]string{"dist/*.tar.gz"}, "dist/app.zip", false},
		{[]string{"*.xml"}, "report.xml", true},
		{[]string{"*.xml"}, "sub/report.xml", false}, // "*" stays in one directory
		{[]string{"report.xml"}, "report.xml", true},
		{[]string{"."}, "anything/at/all", true},
		{[]string{"a", "b/"}, "b/c", true},
		{nil, "bin/app", false},
	} {
		if got := newArtifactCollector(tc.patterns, 0).matches(tc.rel); got != tc.want {
			t.Errorf("patterns %q, path %q: matches = %v, want %v", tc.patterns, tc.rel, got, tc.want)
		}
	}
}

// entry is one entry of a test tar.
type entry struct {
	name, body, link string
	typ              byte
}

// dockerWorkspace is a tar of /workspace as Docker's copy returns it.
func dockerWorkspace(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range append([]entry{{name: "workspace/", typ: tar.TypeDir}}, entries...) {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o644, Linkname: e.link, ModTime: time.Unix(1, 0)}
		if e.typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if e.typ == tar.TypeDir {
			h.Mode = 0o755
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// readArtifact lists a gzip tar's entries as "name" or "name=body" or
// "name->link".
func readArtifact(t *testing.T, b []byte) []string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("the artifact is not gzip: %v", err)
	}
	tr := tar.NewReader(gz)
	var out []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		switch h.Typeflag {
		case tar.TypeReg:
			body, _ := io.ReadAll(tr)
			out = append(out, h.Name+"="+string(body))
		case tar.TypeSymlink:
			out = append(out, h.Name+"->"+h.Linkname)
		default:
			out = append(out, h.Name)
		}
	}
}

func TestCollectKeepsMatchingFilesRelativeToTheWorkspace(t *testing.T) {
	t.Parallel()
	ws := dockerWorkspace(t,
		entry{name: "workspace/bin/", typ: tar.TypeDir},
		entry{name: "workspace/bin/app", body: "ELF", typ: tar.TypeReg},
		entry{name: "workspace/bin/latest", link: "app", typ: tar.TypeSymlink},
		entry{name: "workspace/src/main.go", body: "package main", typ: tar.TypeReg},
		entry{name: "workspace/report.xml", body: "<ok/>", typ: tar.TypeReg},
		entry{name: "workspace/bin/pipe", typ: tar.TypeFifo},
	)
	c := newArtifactCollector([]string{"bin/", "*.xml"}, 0)
	if err := c.collect(bytes.NewReader(ws)); err != nil {
		t.Fatal(err)
	}
	defer c.remove()
	b, err := io.ReadAll(c.file)
	if err != nil {
		t.Fatal(err)
	}
	got := readArtifact(t, b)
	want := []string{"bin/", "bin/app=ELF", "bin/latest->app", "report.xml=<ok/>"}
	if !slices.Equal(got, want) {
		t.Errorf("artifact holds %q, want %q (no source file, no fifo, no workspace/ prefix)", got, want)
	}
	if c.files != 2 {
		t.Errorf("counted %d files, want 2", c.files)
	}
}

// artifactJob runs a job whose executor succeeds and hands collect a
// workspace with bin/app, as the Docker executor would.
func artifactJob(t *testing.T, f *fakeCI, paths ...string) {
	t.Helper()
	artifactJobWithMax(t, f, 0, dockerWorkspace(t, entry{name: "workspace/bin/app", body: "ELF", typ: tar.TypeReg}), paths...)
}

// artifactJobWithMax is artifactJob with ci-svc's limit and a workspace.
func artifactJobWithMax(t *testing.T, f *fakeCI, maxBytes int64, ws []byte, paths ...string) {
	t.Helper()
	a := newTestAgent(f, execFunc(func(_ context.Context, spec Spec, _ io.Writer) Result {
		if spec.Collect == nil {
			t.Error("the job has artifacts.paths but the executor got no Collect")
			return Result{}
		}
		if err := spec.Collect(bytes.NewReader(ws)); err != nil {
			t.Errorf("collect: %v", err)
		}
		return Result{}
	}))
	job := testJob(time.Hour)
	job.ArtifactPaths = paths
	job.ArtifactMaxBytes = maxBytes
	within(t, "RunJob", func() { a.RunJob(context.Background(), job) })
}

func TestRunJobUploadsItsArtifacts(t *testing.T) {
	t.Parallel()
	f := newFakeCI(t)
	artifactJob(t, f, "bin/")

	if f.uploads != 1 {
		t.Fatalf("UploadArtifact was called %d times, want 1", f.uploads)
	}
	if f.uploadJobs[0] != testJobID {
		t.Errorf("first message job_id %q, want %q", f.uploadJobs[0], testJobID)
	}
	if got := readArtifact(t, f.uploaded[0]); !slices.Equal(got, []string{"bin/app=ELF"}) {
		t.Errorf("uploaded %q, want bin/app", got)
	}
	final := onlyFinal(t, f)
	if final.req.GetStatus() != statusSuccess {
		t.Errorf("reported %v, want SUCCESS", final.req.GetStatus())
	}
	if !strings.Contains(final.log, "Uploaded artifacts.tar.gz: 1 files") {
		t.Errorf("log %q does not say what was uploaded", final.log)
	}
}

func TestRunJobArtifactOutcomes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		paths   []string
		err     error
		uploads int
		status  string
		log     string
	}{
		{"nothing matched", []string{"dist/"}, nil, 0, "SUCCESS", "no file matched artifacts.paths (dist)"},
		{"no bucket", []string{"bin/"}, status.Error(codes.FailedPrecondition, "ci-svc has no bucket for artifacts"), 1, "SUCCESS",
			"ci-svc keeps no artifacts: ci-svc has no bucket for artifacts"},
		{"older ci-svc", []string{"bin/"}, status.Error(codes.Unimplemented, "unknown method"), 1, "SUCCESS", "ci-svc keeps no artifacts"},
		{"too large", []string{"bin/"}, status.Error(codes.ResourceExhausted, "larger than 100 MiB"), 1, "FAILED",
			"the artifacts are too large: larger than 100 MiB"},
		{"bucket down", []string{"bin/"}, status.Error(codes.Unavailable, "try again"), sourceAttempts, "FAILED",
			fmt.Sprintf("could not upload the artifacts after %d attempts: try again", sourceAttempts)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeCI(t)
			f.upload = func(int) error { return tc.err }
			artifactJob(t, f, tc.paths...)

			if f.uploads != tc.uploads {
				t.Errorf("UploadArtifact was called %d times, want %d", f.uploads, tc.uploads)
			}
			final := onlyFinal(t, f)
			want := statusSuccess
			if tc.status == "FAILED" {
				want = statusFailed
			}
			if final.req.GetStatus() != want {
				t.Errorf("reported %v, want %v", final.req.GetStatus(), want)
			}
			if want == statusFailed && final.req.GetFailureReason() != reasonSystem {
				t.Errorf("failure reason %v, want RUNNER_SYSTEM_FAILURE", final.req.GetFailureReason())
			}
			if !strings.Contains(final.log, tc.log) {
				t.Errorf("log %q does not contain %q", final.log, tc.log)
			}
		})
	}
}

// A job that keeps one upload retry going succeeds once ci-svc stores it.
func TestRunJobRetriesAnUnavailableUpload(t *testing.T) {
	t.Parallel()
	f := newFakeCI(t)
	f.upload = func(n int) error {
		if n < 3 {
			return status.Error(codes.Unavailable, "bucket busy")
		}
		return nil
	}
	artifactJob(t, f, "bin/")
	if f.uploads != 3 {
		t.Errorf("UploadArtifact was called %d times, want 3", f.uploads)
	}
	if !bytes.Equal(f.uploaded[0], f.uploaded[2]) {
		t.Error("a retry sent different bytes: every attempt must send the whole archive from its start")
	}
	if final := onlyFinal(t, f); final.req.GetStatus() != statusSuccess {
		t.Errorf("reported %v, want SUCCESS", final.req.GetStatus())
	}
}

// Without artifacts.paths the executor gets no Collect, and a failed
// script uploads nothing.
func TestRunJobWithoutArtifactsOrAfterAFailure(t *testing.T) {
	t.Parallel()
	f := newFakeCI(t)
	a := newTestAgent(f, execFunc(func(_ context.Context, spec Spec, _ io.Writer) Result {
		if spec.Collect != nil {
			t.Error("Collect set for a job without artifacts.paths")
		}
		return Result{}
	}))
	within(t, "RunJob", func() { a.RunJob(context.Background(), testJob(time.Hour)) })

	g := newFakeCI(t)
	b := newTestAgent(g, execFunc(func(context.Context, Spec, io.Writer) Result { return Result{ExitCode: 2} }))
	job := testJob(time.Hour)
	job.ArtifactPaths = []string{"bin/"}
	within(t, "RunJob", func() { b.RunJob(context.Background(), job) })
	if g.uploads != 0 {
		t.Errorf("a failed job uploaded artifacts %d times", g.uploads)
	}
}

// Past ci-svc's limit the runner stops collecting and uploads nothing.
func TestRunJobStopsCollectingPastTheLimit(t *testing.T) {
	t.Parallel()
	big := make([]byte, 256<<10)
	_, _ = rand.Read(big) // random bytes do not compress
	ws := dockerWorkspace(t, entry{name: "workspace/bin/app", body: string(big), typ: tar.TypeReg})
	f := newFakeCI(t)
	artifactJobWithMax(t, f, 64<<10, ws, "bin/")

	if f.uploads != 0 {
		t.Errorf("uploaded %d times past the limit", f.uploads)
	}
	final := onlyFinal(t, f)
	if final.req.GetStatus() != statusFailed || final.req.GetFailureReason() != reasonSystem {
		t.Errorf("reported %v %v, want FAILED RUNNER_SYSTEM_FAILURE", final.req.GetStatus(), final.req.GetFailureReason())
	}
	if !strings.Contains(final.log, "larger than ci-svc's limit of 64.0 KiB") {
		t.Errorf("log %q does not name the limit", final.log)
	}
}

// Under the limit nothing changes.
func TestRunJobUploadsUnderTheLimit(t *testing.T) {
	t.Parallel()
	f := newFakeCI(t)
	artifactJobWithMax(t, f, 64<<10, dockerWorkspace(t, entry{name: "workspace/bin/app", body: "ELF", typ: tar.TypeReg}), "bin/")
	if f.uploads != 1 {
		t.Errorf("uploaded %d times, want 1", f.uploads)
	}
}
