package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// sourceRun is what the executor saw of a job's files.
type sourceRun struct {
	ran     bool
	content string // the archive the executor read
	nilSrc  bool   // Spec.Source was nil
	path    string // the temporary file holding it
}

// runWithSource runs one job against f and returns what the executor got.
func runWithSource(t *testing.T, f *fakeCI) *sourceRun {
	t.Helper()
	got := &sourceRun{}
	a := newTestAgent(f, execFunc(func(_ context.Context, spec Spec, _ io.Writer) Result {
		got.ran = true
		if spec.Source == nil {
			got.nilSrc = true
			return Result{}
		}
		if file, ok := spec.Source.(*os.File); ok {
			got.path = file.Name()
		}
		b, err := io.ReadAll(spec.Source)
		if err != nil {
			t.Errorf("read the job's files: %v", err)
		}
		got.content = string(b)
		return Result{}
	}))
	within(t, "RunJob", func() { a.RunJob(context.Background(), testJob(time.Hour)) })
	return got
}

func TestRunJobGetsSource(t *testing.T) {
	t.Parallel()
	f := newFakeCI(t)
	f.source = func(int) ([][]byte, error) { return [][]byte{[]byte("tar "), []byte("bytes")}, nil }
	got := runWithSource(t, f)

	if got.content != "tar bytes" {
		t.Errorf("the executor got %q, want the whole archive %q", got.content, "tar bytes")
	}
	if got.path == "" {
		t.Fatal("the executor got no temporary file")
	}
	if _, err := os.Stat(got.path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the temporary file %s is still there after the job (%v)", got.path, err)
	}
	final := onlyFinal(t, f)
	if final.req.GetStatus() != statusSuccess {
		t.Errorf("reported %v, want SUCCESS", final.req.GetStatus())
	}
	if !strings.Contains(final.log, "Got the commit's files from ci-svc (9 B).") {
		t.Errorf("log %q does not say the files came", final.log)
	}
}

// A stream that fails midway is discarded, never used: the next attempt
// starts again from an empty file.
func TestRunJobRetriesSourceAndDiscardsACutStream(t *testing.T) {
	t.Parallel()
	f := newFakeCI(t)
	f.source = func(n int) ([][]byte, error) {
		switch n {
		case 1:
			return [][]byte{[]byte("partial and longer than the rest")}, status.Error(codes.Unavailable, "git-svc went away")
		case 2:
			return nil, status.Error(codes.DeadlineExceeded, "slow")
		}
		return [][]byte{[]byte("whole")}, nil
	}
	got := runWithSource(t, f)

	if got.content != "whole" {
		t.Errorf("the executor got %q, want only the last, complete stream %q", got.content, "whole")
	}
	if f.sources != 3 {
		t.Errorf("GetJobSource was called %d times, want 3", f.sources)
	}
}

func TestRunJobSourceFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		calls int
		log   string
	}{
		{"too large", status.Error(codes.ResourceExhausted, "the commit's files are larger than ci-svc's limit of 256 MiB"), 1,
			"could not get the commit's files: the commit's files are larger than ci-svc's limit of 256 MiB"},
		{"commit gone", status.Error(codes.FailedPrecondition, "the job's commit is no longer in its repository"), 1,
			"could not get the commit's files: the job's commit is no longer in its repository"},
		{"never reachable", status.Error(codes.Unavailable, "no git-svc"), sourceAttempts,
			fmt.Sprintf("could not get the commit's files after %d attempts: no git-svc", sourceAttempts)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeCI(t)
			f.source = func(int) ([][]byte, error) { return [][]byte{[]byte("cut")}, tc.err }
			got := runWithSource(t, f)

			if got.ran {
				t.Error("the job ran without its files")
			}
			if f.sources != tc.calls {
				t.Errorf("GetJobSource was called %d times, want %d", f.sources, tc.calls)
			}
			final := onlyFinal(t, f)
			if req := final.req; req.GetStatus() != statusFailed || req.GetFailureReason() != reasonSystem || req.ExitCode != nil {
				t.Errorf("reported %v %v, want FAILED RUNNER_SYSTEM_FAILURE without exit code", req.GetStatus(), req.GetFailureReason())
			}
			if !strings.Contains(final.log, tc.log) {
				t.Errorf("log %q does not contain %q", final.log, tc.log)
			}
		})
	}
}

// An older ci-svc has no GetJobSource: the job runs in an empty workspace,
// as before, and the log says so.
func TestRunJobWithoutGetJobSource(t *testing.T) {
	t.Parallel()
	f := newFakeCI(t)
	f.source = func(int) ([][]byte, error) { return nil, status.Error(codes.Unimplemented, "unknown method") }
	got := runWithSource(t, f)

	if !got.ran || !got.nilSrc {
		t.Errorf("ran %v with a nil source %v, want a run without files", got.ran, got.nilSrc)
	}
	final := onlyFinal(t, f)
	if final.req.GetStatus() != statusSuccess {
		t.Errorf("reported %v, want SUCCESS", final.req.GetStatus())
	}
	if !strings.Contains(final.log, "this ci-svc sends no job files; /workspace starts empty") {
		t.Errorf("log %q has no warning", final.log)
	}
}

func TestRunJobEmptySource(t *testing.T) {
	t.Parallel()
	f := newFakeCI(t)
	got := runWithSource(t, f)

	if !got.ran || !got.nilSrc {
		t.Errorf("ran %v with a nil source %v, want a run without files", got.ran, got.nilSrc)
	}
	if final := onlyFinal(t, f); strings.Contains(final.log, "Got the commit's files") {
		t.Errorf("log %q claims files came", final.log)
	}
}

func TestByteSize(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 12_595: "12.3 KiB", 4 << 20: "4.0 MiB"} {
		if got := byteSize(n); got != want {
			t.Errorf("byteSize(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestJitterStaysBetweenHalfAndWhole(t *testing.T) {
	t.Parallel()
	for _, d := range []time.Duration{0, 1, 2, time.Millisecond, time.Second, 30 * time.Second} {
		seen := map[time.Duration]bool{}
		for range 200 {
			got := jitter(d)
			if got < d/2 || got > d {
				t.Fatalf("jitter(%v) = %v, want between %v and %v", d, got, d/2, d)
			}
			seen[got] = true
		}
		if d >= time.Millisecond && len(seen) < 2 {
			t.Errorf("jitter(%v) always gave the same wait: the jobs of a stage would retry together", d)
		}
	}
}
