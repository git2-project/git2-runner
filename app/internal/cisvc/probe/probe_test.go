package probe

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// switchable is a dependency the test turns on and off.
type switchable struct{ down atomic.Bool }

func (s *switchable) probe(context.Context) error {
	if s.down.Load() {
		return errors.New("dial tcp 10.0.0.7:6379: connection refused")
	}
	return nil
}

func get(t *testing.T, h http.Handler) (int, Report) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil))
	var r Report
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return rec.Code, r
}

func TestReportFollowsTheChecks(t *testing.T) {
	t.Parallel()
	pg, redis := &switchable{}, &switchable{}
	var mu sync.Mutex
	var changes []string
	p := New([]Check{{Postgres, pg.probe}, {Redis, redis.probe}}, time.Second, quiet, func(name string, up bool) {
		mu.Lock()
		defer mu.Unlock()
		changes = append(changes, name+map[bool]string{true: " up", false: " down"}[up])
	})

	// Before the first check: unhealthy, nothing listed.
	if code, r := get(t, p); code != http.StatusServiceUnavailable || r.Status != "unhealthy" || len(r.Checks) != 0 {
		t.Fatalf("before any check: %d %+v", code, r)
	}

	p.CheckNow(t.Context())
	code, r := get(t, p)
	if code != http.StatusOK || r.Status != "ok" || r.Checks[Postgres] != "up" || r.Checks[Redis] != "up" || r.CheckedAt == nil {
		t.Fatalf("all up: %d %+v", code, r)
	}

	redis.down.Store(true)
	p.CheckNow(t.Context())
	code, r = get(t, p)
	if code != http.StatusServiceUnavailable || r.Status != "unhealthy" || r.Checks[Redis] != "down" || r.Checks[Postgres] != "up" {
		t.Fatalf("redis down: %d %+v", code, r)
	}
	// The error names a host: it must not reach the report.
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil))
	if strings.Contains(rec.Body.String(), "10.0.0.7") {
		t.Errorf("the report leaks the error: %s", rec.Body.String())
	}

	p.CheckNow(t.Context()) // still down: no new change
	redis.down.Store(false)
	p.CheckNow(t.Context())

	mu.Lock()
	defer mu.Unlock()
	got := strings.Join(changes, ",")
	// The first round's order depends on the goroutines.
	if got != "postgres up,redis up,redis down,redis up" && got != "redis up,postgres up,redis down,redis up" {
		t.Errorf("changes = %s", got)
	}
}

func TestSlowCheckTimesOut(t *testing.T) {
	t.Parallel()
	slow := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	p := New([]Check{{Bucket, slow}}, 20*time.Millisecond, quiet, nil)
	start := time.Now()
	p.CheckNow(t.Context())
	if time.Since(start) > 2*time.Second {
		t.Fatal("CheckNow waited past the timeout")
	}
	if st := p.Snapshot()[Bucket]; st.Up || st.CheckedAt.IsZero() {
		t.Errorf("bucket = %+v, want down", st)
	}
}

func TestShutdownIsNotAResult(t *testing.T) {
	t.Parallel()
	p := New([]Check{{Postgres, func(ctx context.Context) error { return ctx.Err() }}}, time.Second, quiet, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p.CheckNow(ctx)
	if _, ok := p.Snapshot()[Postgres]; ok {
		t.Error("a check canceled by shutdown was recorded")
	}
}

func TestRunChecksEveryInterval(t *testing.T) {
	t.Parallel()
	var n atomic.Int32
	p := New([]Check{{Postgres, func(context.Context) error { n.Add(1); return nil }}}, time.Second, quiet, nil)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { p.Run(ctx, 10*time.Millisecond); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for n.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if n.Load() < 3 {
		t.Errorf("%d checks, want at least 3", n.Load())
	}
}

func TestOnlyGetAndHead(t *testing.T) {
	t.Parallel()
	p := New(nil, time.Second, quiet, nil)
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/healthz", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodHead, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable || rec.Body.Len() != 0 {
		t.Errorf("HEAD: %d, body %q", rec.Code, rec.Body.String())
	}
}
