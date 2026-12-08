// Package probe checks the services ci-svc depends on (PostgreSQL, Redis
// and the bucket) every few seconds, and reports the results on the
// health endpoint (FR-07), in the gRPC health service and in the metrics.
//
// A dependency that is down never stops ci-svc: it keeps serving and
// recovers when the dependency is back. The results only say what an
// operator or the console's health dashboard (FR-69) should look at.
package probe

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"sync"
	"time"
)

// Names of the dependencies, as they are reported.
const (
	Postgres = "postgres"
	Redis    = "redis"
	Bucket   = "bucket"
)

// Check is one dependency to check.
type Check struct {
	// Name is how the dependency is reported, such as Postgres.
	Name string
	// Probe returns nil when the dependency answers.
	Probe func(ctx context.Context) error
}

// Status is the latest result of one check.
type Status struct {
	Up        bool
	CheckedAt time.Time
}

// Prober runs the checks and keeps their latest results.
type Prober struct {
	checks   []Check
	timeout  time.Duration
	log      *slog.Logger
	onChange func(name string, up bool)

	mu     sync.RWMutex
	status map[string]Status
}

// New returns a Prober for checks. Each check gets timeout to answer.
// onChange, if not nil, is called with a dependency's first result and
// every time it goes up or down.
func New(checks []Check, timeout time.Duration, log *slog.Logger, onChange func(name string, up bool)) *Prober {
	return &Prober{checks: checks, timeout: timeout, log: log, onChange: onChange, status: map[string]Status{}}
}

// CheckNow runs every check once, at the same time, and records the
// results.
func (p *Prober) CheckNow(ctx context.Context) {
	var wg sync.WaitGroup
	for _, c := range p.checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, p.timeout)
			defer cancel()
			err := c.Probe(cctx)
			if ctx.Err() != nil {
				return // shutting down: not a result
			}
			p.record(c.Name, err)
		}()
	}
	wg.Wait()
}

func (p *Prober) record(name string, err error) {
	up := err == nil
	p.mu.Lock()
	prev, seen := p.status[name]
	p.status[name] = Status{Up: up, CheckedAt: time.Now()}
	p.mu.Unlock()
	if seen && prev.Up == up {
		return
	}
	switch {
	case !up:
		// The error may name a host; it goes to the log, never to clients.
		p.log.Warn("dependency is down", slog.String("dependency", name), slog.String("err", err.Error()))
	case seen:
		p.log.Info("dependency is up again", slog.String("dependency", name))
	}
	if p.onChange != nil {
		p.onChange(name, up)
	}
}

// Run checks every interval until ctx ends. Call CheckNow first for a
// result at startup.
func (p *Prober) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			p.CheckNow(ctx)
		}
	}
}

// Snapshot returns the latest status of each dependency checked so far.
func (p *Prober) Snapshot() map[string]Status {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make(map[string]Status, len(p.status))
	for k, v := range p.status {
		out[k] = v
	}
	return out
}

// Report is the body of GET /healthz.
type Report struct {
	// Status is "ok" when every dependency is up, else "unhealthy".
	Status string `json:"status"`
	// Checks is each dependency's state, "up" or "down". A dependency that
	// is not configured (Redis or the bucket) is not listed.
	Checks map[string]string `json:"checks"`
	// CheckedAt is when the oldest of these results was taken.
	CheckedAt *time.Time `json:"checked_at,omitempty"`
}

// Report returns the current report, and whether every dependency is up.
// Before the first check it is unhealthy with no checks.
func (p *Prober) Report() (Report, bool) {
	snap := p.Snapshot()
	r := Report{Status: "ok", Checks: map[string]string{}}
	names := make([]string, 0, len(snap))
	for name := range snap {
		names = append(names, name)
	}
	sort.Strings(names)
	healthy := len(snap) > 0
	for _, name := range names {
		st := snap[name]
		state := "up"
		if !st.Up {
			state, healthy = "down", false
		}
		r.Checks[name] = state
		if r.CheckedAt == nil || st.CheckedAt.Before(*r.CheckedAt) {
			at := st.CheckedAt.UTC()
			r.CheckedAt = &at
		}
	}
	if !healthy {
		r.Status = "unhealthy"
	}
	return r, healthy
}

// ServeHTTP answers GET /healthz: 200 with the report when every
// dependency is up, 503 with it when one is down. It never runs a check
// itself, so callers cannot load the dependencies through it.
func (p *Prober) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	report, healthy := p.Report()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	code := http.StatusOK
	if !healthy {
		code = http.StatusServiceUnavailable
	}
	w.WriteHeader(code)
	if r.Method == http.MethodGet {
		_ = json.NewEncoder(w).Encode(report)
	}
}
