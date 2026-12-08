package metrics

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/git2-project/git2-runner/app/internal/cisvc/pipeline"
	"github.com/git2-project/git2-runner/app/internal/cisvc/probe"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func sampleStats() pipeline.Stats {
	since := time.Now().Add(-90 * time.Second)
	return pipeline.Stats{
		Overview: pipeline.Overview{
			RunnersOnline: 2, RunnersOffline: 1, RunnersPaused: 1, RunnersDockerUnreachable: 1,
			JobsPending: 3, JobsRunning: 2, OldestPendingSince: &since,
		},
		Pipelines: map[pipeline.Status]int64{"success": 7, "failed": 2},
		JobsFinished: map[pipeline.FinishedKey]int64{
			{Status: "success"}:                       20,
			{Status: "failed", Reason: "runner_lost"}: 1,
		},
		JobDuration:  pipeline.Histogram{Count: 21, Sum: 300, Bounds: []float64{5, 60}, Buckets: []uint64{4, 18}},
		QueueWait:    pipeline.Histogram{Count: 21, Sum: 42, Bounds: []float64{1, 10}, Buckets: []uint64{10, 20}},
		InboxPending: 4, OutboxPending: 5,
	}
}

func scrape(t *testing.T, h http.Handler) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics: %d %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestExportsTheStats(t *testing.T) {
	t.Parallel()
	deps := func() map[string]probe.Status {
		return map[string]probe.Status{probe.Postgres: {Up: true}, probe.Redis: {Up: false}}
	}
	m := New(func(context.Context) (pipeline.Stats, error) { return sampleStats(), nil }, deps, quiet)
	body := scrape(t, m.Handler(nil))
	for _, want := range []string{
		`git2_ci_stats_up 1`,
		`git2_ci_runners{state="online"} 2`,
		`git2_ci_runners{state="offline"} 1`,
		`git2_ci_runners{state="paused"} 1`,
		`git2_ci_runners_docker_unreachable 1`,
		`git2_ci_jobs{status="pending"} 3`,
		`git2_ci_jobs{status="running"} 2`,
		`git2_ci_pipelines{status="success"} 7`,
		`git2_ci_pipelines{status="running"} 0`,
		`git2_ci_jobs_finished_total{failure_reason="none",status="success"} 20`,
		`git2_ci_jobs_finished_total{failure_reason="runner_lost",status="failed"} 1`,
		`git2_ci_job_duration_seconds_bucket{le="5"} 4`,
		`git2_ci_job_duration_seconds_bucket{le="60"} 18`,
		`git2_ci_job_duration_seconds_bucket{le="+Inf"} 21`,
		`git2_ci_job_duration_seconds_sum 300`,
		`git2_ci_job_queue_wait_seconds_count 21`,
		`git2_ci_events_pending{box="inbox"} 4`,
		`git2_ci_events_pending{box="outbox"} 5`,
		`git2_ci_dependency_up{dependency="postgres"} 1`,
		`git2_ci_dependency_up{dependency="redis"} 0`,
		`go_goroutines`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
	if !strings.Contains(body, "git2_ci_oldest_pending_job_age_seconds 9") && !strings.Contains(body, "git2_ci_oldest_pending_job_age_seconds 8") {
		t.Errorf("oldest pending age is not about 90 s:\n%s", grep(body, "oldest"))
	}
}

func grep(body, s string) string {
	var out []string
	for _, l := range strings.Split(body, "\n") {
		if strings.Contains(l, s) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func TestStatsAreCached(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	m := New(func(context.Context) (pipeline.Stats, error) {
		reads.Add(1)
		return sampleStats(), nil
	}, nil, quiet)
	h := m.Handler(nil)
	scrape(t, h)
	scrape(t, h)
	if n := reads.Load(); n != 1 {
		t.Errorf("%d database reads for two scrapes within %s, want 1", n, cacheFor)
	}
}

func TestFailedStatsKeepTheOthers(t *testing.T) {
	t.Parallel()
	m := New(func(context.Context) (pipeline.Stats, error) {
		return pipeline.Stats{}, errors.New("connection refused")
	}, nil, quiet)
	body := scrape(t, m.Handler(nil))
	if !strings.Contains(body, "git2_ci_stats_up 0") || !strings.Contains(body, "go_goroutines") {
		t.Errorf("want stats_up 0 and the process metrics:\n%s", grep(body, "git2_ci"))
	}
	if strings.Contains(body, "git2_ci_runners") {
		t.Error("runner numbers exported without a database read")
	}
}

func TestHealthzIsMounted(t *testing.T) {
	t.Parallel()
	m := New(nil, nil, quiet)
	health := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	rec := httptest.NewRecorder()
	m.Handler(health).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusTeapot {
		t.Errorf("/healthz: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	m.Handler(nil).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("/healthz without a health handler: %d", rec.Code)
	}
}

func TestInterceptorsCountRequests(t *testing.T) {
	t.Parallel()
	m := New(nil, nil, quiet)
	unary := m.UnaryInterceptor()
	info := &grpc.UnaryServerInfo{FullMethod: "/ci.v1.PipelineService/GetPipeline"}
	ok := func(context.Context, any) (any, error) { return "ok", nil }
	missing := func(context.Context, any) (any, error) { return nil, status.Error(codes.NotFound, "no") }
	for range 2 {
		if _, err := unary(t.Context(), nil, info, ok); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := unary(t.Context(), nil, info, missing); status.Code(err) != codes.NotFound {
		t.Fatalf("the interceptor changed the error: %v", err)
	}
	stream := m.StreamInterceptor()
	sinfo := &grpc.StreamServerInfo{FullMethod: "/ci.v1.PipelineService/StreamJobLog"}
	_ = stream(nil, nil, sinfo, func(any, grpc.ServerStream) error { return status.Error(codes.Canceled, "gone") })

	body := scrape(t, m.Handler(nil))
	for _, want := range []string{
		`git2_ci_grpc_requests_total{code="OK",method="/ci.v1.PipelineService/GetPipeline"} 2`,
		`git2_ci_grpc_requests_total{code="NotFound",method="/ci.v1.PipelineService/GetPipeline"} 1`,
		`git2_ci_grpc_requests_total{code="Canceled",method="/ci.v1.PipelineService/StreamJobLog"} 1`,
		`git2_ci_grpc_request_duration_seconds_count{method="/ci.v1.PipelineService/GetPipeline"} 3`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s\n%s", want, grep(body, "grpc"))
		}
	}
	if strings.Contains(body, `git2_ci_grpc_request_duration_seconds_count{method="/ci.v1.PipelineService/StreamJobLog"}`) {
		t.Error("a stream was timed")
	}
}
