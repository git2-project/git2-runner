package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	civ1 "github.com/git2-project/git2-runner/app/gen/go/ci/v1"
)

// sourceAttempts is how often the agent asks for a job's files before it
// fails the job.
const sourceAttempts = 4

// errLocal marks a failure on the runner's own host while it stores a
// job's files: asking ci-svc again would not help.
var errLocal = errors.New("store the job's files")

// fetchSource downloads the files of the job's commit (GetJobSource) to a
// temporary file, and returns it rewound, or nil for an empty archive.
// The caller closes and removes it.
//
// Only a stream that ended without an error holds the whole archive, so
// every attempt starts the file again. A retryable code is asked again a
// few times. An older ci-svc without GetJobSource gives nil and a warning:
// the job then starts in an empty workspace, as before.
//
// It returns a failed Result when the job cannot get its files, and nil
// with no file when ctx ended (the caller says why).
func (a *Agent) fetchSource(ctx context.Context, log *slog.Logger, jobID string, out io.Writer) (*os.File, *Result) {
	fail := func(format string, args ...any) (*os.File, *Result) {
		fmt.Fprintf(out, "\x1b[31;1mERROR: "+format+"\x1b[0m\n", args...)
		return nil, &Result{ExitCode: -1, Failure: civ1.JobFailureReason_JOB_FAILURE_REASON_RUNNER_SYSTEM_FAILURE}
	}
	f, err := os.CreateTemp("", "git2-job-source-*.tar")
	if err != nil {
		log.Error("create a temporary file for the job's files", slog.String("err", err.Error()))
		return fail("the runner could not store the commit's files.")
	}
	keep := false
	defer func() {
		if !keep {
			removeSource(f)
		}
	}()

	tm := a.timing()
	backoff := tm.backoff
	for attempt := 1; ; attempt++ {
		size, err := a.downloadSource(ctx, jobID, f)
		code := status.Code(err)
		switch {
		case err == nil && size == 0:
			return nil, nil
		case err == nil:
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				log.Error("rewind the job's files", slog.String("err", err.Error()))
				return fail("the runner could not store the commit's files.")
			}
			fmt.Fprintf(out, "Got the commit's files from ci-svc (%s).\n", byteSize(size))
			keep = true
			return f, nil
		case ctx.Err() != nil:
			return nil, nil
		case errors.Is(err, errLocal):
			log.Error("store the job's files", slog.String("err", err.Error()))
			return fail("the runner could not store the commit's files.")
		case code == codes.Unimplemented:
			fmt.Fprintln(out, "\x1b[33;1mWARNING: this ci-svc sends no job files; /workspace starts empty.\x1b[0m")
			return nil, nil
		case !retryableSource(code):
			return fail("could not get the commit's files: %s", status.Convert(err).Message())
		case attempt == sourceAttempts:
			log.Error("get the job's files", slog.String("err", err.Error()), slog.Int("attempts", attempt))
			return fail("could not get the commit's files after %d attempts: %s", attempt, status.Convert(err).Message())
		}
		log.Warn("get the job's files", slog.String("err", err.Error()), slog.Duration("retry_in", backoff))
		sleep(ctx, backoff)
		backoff = min(backoff*2, tm.maxBackoff)
	}
}

// downloadSource writes one GetJobSource stream to f, from its start. It
// returns the size, and an error unless the stream ended cleanly.
func (a *Agent) downloadSource(ctx context.Context, jobID string, f *os.File) (int64, error) {
	if err := f.Truncate(0); err != nil {
		return 0, fmt.Errorf("%w: %w", errLocal, err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, fmt.Errorf("%w: %w", errLocal, err)
	}
	ctx, cancel := context.WithTimeout(ctx, a.timing().source)
	defer cancel()
	stream, err := a.Client.GetJobSource(ctx, &civ1.GetJobSourceRequest{JobId: jobID})
	if err != nil {
		return 0, err
	}
	var n int64
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		k, err := f.Write(msg.GetData())
		n += int64(k)
		if err != nil {
			return n, fmt.Errorf("%w: %w", errLocal, err)
		}
	}
}

// retryableSource reports whether GetJobSource may succeed if asked again.
func retryableSource(code codes.Code) bool {
	switch code {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Internal, codes.Unknown, codes.Aborted:
		return true
	}
	return false
}

// removeSource closes and deletes a downloaded archive.
func removeSource(f *os.File) {
	_ = f.Close()
	_ = os.Remove(f.Name())
}

// byteSize formats n for a job log: "512 B", "12.3 KiB", "4.0 MiB".
func byteSize(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
}
