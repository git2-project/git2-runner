// Package metrics exports ci-svc's Prometheus metrics (NFR-32) and serves
// them with the health report on ci-svc's metrics port.
//
// Most numbers come from the database when Prometheus scrapes, cached for
// a few seconds (pipeline.Stats). They are the same on every replica and
// survive restarts, so dashboards should take max() of them across
// replicas, not sum(). Only the gRPC request metrics are counted in each
// process, and those add up across replicas.
package metrics

import (
	"context"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"

	"github.com/git2-project/git2-runner/app/internal/cisvc/pipeline"
	"github.com/git2-project/git2-runner/app/internal/cisvc/probe"
)

// Namespace starts every metric name ci-svc exports.
const Namespace = "git2_ci"

// cacheFor is how long one read of the database stats is reused, so
// several scrapers do not each scan ci_svc.jobs.
const cacheFor = 10 * time.Second

// statsTimeout bounds one read of the database stats.
const statsTimeout = 5 * time.Second

// Metrics holds ci-svc's metrics registry.
type Metrics struct {
	registry *prometheus.Registry
	requests *prometheus.CounterVec
	seconds  *prometheus.HistogramVec
}

// StatsFunc reads the database numbers, such as pipeline.Service.Stats
// with the runners' online window.
type StatsFunc func(ctx context.Context) (pipeline.Stats, error)

// DepsFunc returns the latest dependency checks, such as
// probe.Prober.Snapshot.
type DepsFunc func() map[string]probe.Status

// New builds the registry. stats and deps may be nil, for a process
// without a database (tests).
func New(stats StatsFunc, deps DepsFunc, log *slog.Logger) *Metrics {
	reg := prometheus.NewRegistry()
	m := &Metrics{
		registry: reg,
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: Namespace, Name: "grpc_requests_total",
			Help: "gRPC requests this ci-svc process finished, by full method name and status code.",
		}, []string{"method", "code"}),
		seconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: Namespace, Name: "grpc_request_duration_seconds",
			Help:    "How long unary gRPC requests took in this ci-svc process, by full method name. Streams are counted in grpc_requests_total only.",
			Buckets: prometheus.DefBuckets,
		}, []string{"method"}),
	}
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.requests, m.seconds,
	)
	if stats != nil {
		reg.MustRegister(&statsCollector{stats: stats, log: log})
	}
	if deps != nil {
		reg.MustRegister(&depsCollector{deps: deps})
	}
	return m
}

// Registry is the registry behind Handler, for tests.
func (m *Metrics) Registry() *prometheus.Registry { return m.registry }

// Handler serves GET /metrics and, if health is not nil, GET /healthz.
func (m *Metrics) Handler(health http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{
		// A failed collector leaves out its metrics but keeps the others.
		ErrorHandling: promhttp.ContinueOnError,
	}))
	if health != nil {
		mux.Handle("/healthz", health)
	}
	return mux
}

// UnaryInterceptor counts and times unary requests.
func (m *Metrics) UnaryInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		start := time.Now()
		resp, err := handler(ctx, req)
		m.seconds.WithLabelValues(info.FullMethod).Observe(time.Since(start).Seconds())
		m.requests.WithLabelValues(info.FullMethod, status.Code(err).String()).Inc()
		return resp, err
	}
}

// StreamInterceptor counts streams when they end. A log stream or a
// runner's long poll can last minutes, so they are not timed.
func (m *Metrics) StreamInterceptor() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		err := handler(srv, ss)
		m.requests.WithLabelValues(info.FullMethod, status.Code(err).String()).Inc()
		return err
	}
}

func desc(name, help string, labels ...string) *prometheus.Desc {
	return prometheus.NewDesc(prometheus.BuildFQName(Namespace, "", name), help, labels, nil)
}

var (
	descStatsUp = desc("stats_up",
		"1 when the database numbers below were read on this scrape (or within the last 10 s), 0 when the read failed.")
	descRunners = desc("runners",
		"Runners by state: online (asked for work within 90 s and not paused), offline, or paused.", "state")
	descRunnersDocker = desc("runners_docker_unreachable",
		"Online runners whose latest health report says their Docker daemon does not answer.")
	descJobs = desc("jobs",
		"Jobs waiting for a runner (pending) or running now.", "status")
	descOldestPending = desc("oldest_pending_job_age_seconds",
		"How long the job that has waited longest for a runner has waited; 0 when none waits.")
	descPipelines = desc("pipelines",
		"Every pipeline by its status now. A retry moves a finished pipeline back to running.", "status")
	descJobsFinished = desc("jobs_finished_total",
		"Finished job attempts by status and failure reason (none, script_failure, timeout, runner_lost, image_pull_failure, runner_system_failure).",
		"status", "failure_reason")
	descJobDuration = desc("job_duration_seconds",
		"How long finished jobs ran, from start to finish.")
	descQueueWait = desc("job_queue_wait_seconds",
		"How long started jobs waited for a runner, from queued to started.")
	descEvents = desc("events_pending",
		"Events not handled yet (inbox, pushes from git-svc) or not delivered yet (outbox).", "box")
	descDepUp = desc("dependency_up",
		"1 when the dependency answered ci-svc's latest check (every 10 s), 0 when it did not. Redis and the bucket appear only when configured.",
		"dependency")
)

// statsCollector exports pipeline.Stats.
type statsCollector struct {
	stats StatsFunc
	log   *slog.Logger

	mu   sync.Mutex
	last pipeline.Stats
	at   time.Time
}

func (c *statsCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{descStatsUp, descRunners, descRunnersDocker, descJobs, descOldestPending,
		descPipelines, descJobsFinished, descJobDuration, descQueueWait, descEvents} {
		ch <- d
	}
}

// read returns the cached stats, or reads them again when they are older
// than cacheFor.
func (c *statsCollector) read() (pipeline.Stats, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && time.Since(c.at) < cacheFor {
		return c.last, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), statsTimeout)
	defer cancel()
	st, err := c.stats(ctx)
	if err != nil {
		if c.log != nil {
			c.log.Warn("metrics: reading the database stats failed", slog.String("err", err.Error()))
		}
		return pipeline.Stats{}, false
	}
	c.last, c.at = st, time.Now()
	return st, true
}

func (c *statsCollector) Collect(ch chan<- prometheus.Metric) {
	st, ok := c.read()
	if !ok {
		ch <- prometheus.MustNewConstMetric(descStatsUp, prometheus.GaugeValue, 0)
		return
	}
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}
	gauge(descStatsUp, 1)
	o := st.Overview
	gauge(descRunners, float64(o.RunnersOnline), "online")
	gauge(descRunners, float64(o.RunnersOffline), "offline")
	gauge(descRunners, float64(o.RunnersPaused), "paused")
	gauge(descRunnersDocker, float64(o.RunnersDockerUnreachable))
	gauge(descJobs, float64(o.JobsPending), "pending")
	gauge(descJobs, float64(o.JobsRunning), "running")
	oldest := 0.0
	if o.OldestPendingSince != nil {
		oldest = max(time.Since(*o.OldestPendingSince).Seconds(), 0)
	}
	gauge(descOldestPending, oldest)

	// Every status appears, 0 included, so a query never misses a series.
	for _, s := range []pipeline.Status{"pending", "running", "success", "failed", "canceled"} {
		gauge(descPipelines, float64(st.Pipelines[s]), string(s))
	}
	keys := make([]pipeline.FinishedKey, 0, len(st.JobsFinished))
	for k := range st.JobsFinished {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return string(keys[i].Status)+"/"+string(keys[i].Reason) < string(keys[j].Status)+"/"+string(keys[j].Reason)
	})
	for _, k := range keys {
		reason := string(k.Reason)
		if reason == "" {
			reason = "none"
		}
		ch <- prometheus.MustNewConstMetric(descJobsFinished, prometheus.CounterValue,
			float64(st.JobsFinished[k]), string(k.Status), reason)
	}
	ch <- constHistogram(descJobDuration, st.JobDuration)
	ch <- constHistogram(descQueueWait, st.QueueWait)
	gauge(descEvents, float64(st.InboxPending), "inbox")
	gauge(descEvents, float64(st.OutboxPending), "outbox")
}

func constHistogram(d *prometheus.Desc, h pipeline.Histogram) prometheus.Metric {
	buckets := make(map[float64]uint64, len(h.Bounds))
	for i, b := range h.Bounds {
		if i < len(h.Buckets) {
			buckets[b] = h.Buckets[i]
		}
	}
	return prometheus.MustNewConstHistogram(d, h.Count, h.Sum, buckets)
}

// depsCollector exports the dependency checks.
type depsCollector struct {
	deps DepsFunc
}

func (c *depsCollector) Describe(ch chan<- *prometheus.Desc) { ch <- descDepUp }

func (c *depsCollector) Collect(ch chan<- prometheus.Metric) {
	snap := c.deps()
	names := make([]string, 0, len(snap))
	for n := range snap {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		v := 0.0
		if snap[n].Up {
			v = 1
		}
		ch <- prometheus.MustNewConstMetric(descDepUp, prometheus.GaugeValue, v, strings.ToLower(n))
	}
}
