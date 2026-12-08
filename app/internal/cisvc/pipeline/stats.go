package pipeline

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Stats is what ci-svc's metrics endpoint exports from the database
// (NFR-32). Everything is read from ci_svc at once, so every replica
// reports the same numbers and a restart loses nothing.
type Stats struct {
	// Overview is the runners and the queue, as GetOverview reports them.
	Overview Overview
	// Pipelines counts every pipeline by its status now.
	Pipelines map[Status]int64
	// JobsFinished counts every finished job attempt by status and failure
	// reason. A finished attempt never changes, so these only grow.
	JobsFinished map[FinishedKey]int64
	// JobDuration is how long finished jobs ran, from start to finish.
	JobDuration Histogram
	// QueueWait is how long started jobs waited for a runner.
	QueueWait Histogram
	// InboxPending and OutboxPending count events not handled or not
	// delivered yet.
	InboxPending  int64
	OutboxPending int64
}

// FinishedKey is a finished job's status and failure reason ("" for none).
type FinishedKey struct {
	Status JobStatus
	Reason FailureReason
}

// Histogram counts observations by upper bound, the way Prometheus does:
// Buckets[i] counts the observations at most Bounds[i] seconds, so the
// counts never decrease along the bounds.
type Histogram struct {
	Count   uint64
	Sum     float64
	Bounds  []float64
	Buckets []uint64
}

// Bucket bounds in seconds. A job runs for seconds to an hour; most wait
// for a runner for under a minute.
var (
	JobDurationBounds = []float64{5, 10, 30, 60, 120, 300, 600, 1200, 1800, 3600, 7200}
	QueueWaitBounds   = []float64{1, 2, 5, 10, 30, 60, 120, 300, 600, 1800, 3600}
)

// jobDurationSQL and queueWaitSQL read one histogram in one pass over
// ci_svc.jobs. The bounds are constants above, never input.
var (
	jobDurationSQL = histogramSQL(
		"extract(epoch FROM finished_at - started_at)::float8",
		"started_at IS NOT NULL AND finished_at IS NOT NULL", JobDurationBounds)
	queueWaitSQL = histogramSQL(
		"extract(epoch FROM started_at - queued_at)::float8",
		"started_at IS NOT NULL AND queued_at IS NOT NULL", QueueWaitBounds)
)

func histogramSQL(value, where string, bounds []float64) string {
	var b strings.Builder
	b.WriteString("SELECT count(*), COALESCE(sum(d), 0)::float8")
	for _, x := range bounds {
		fmt.Fprintf(&b, ", count(*) FILTER (WHERE d <= %s)", strconv.FormatFloat(x, 'f', -1, 64))
	}
	fmt.Fprintf(&b, " FROM (SELECT %s AS d FROM ci_svc.jobs WHERE %s) t", value, where)
	return b.String()
}

// Stats reads the numbers of Stats. onlineWindow is as for Overview. It
// scans ci_svc.jobs a few times, so callers should not ask more than every
// few seconds; the metrics endpoint caches it.
func (s *Service) Stats(ctx context.Context, onlineWindow time.Duration) (Stats, error) {
	o, err := s.Overview(ctx, onlineWindow)
	if err != nil {
		return Stats{}, err
	}
	st := Stats{Overview: o, Pipelines: map[Status]int64{}, JobsFinished: map[FinishedKey]int64{}}

	rows, err := s.pool.Query(ctx, `SELECT status, count(*) FROM ci_svc.pipelines GROUP BY status`)
	if err != nil {
		return Stats{}, fmt.Errorf("stats: pipelines: %w", err)
	}
	for rows.Next() {
		var status string
		var n int64
		if err := rows.Scan(&status, &n); err != nil {
			rows.Close()
			return Stats{}, fmt.Errorf("stats: pipelines: %w", err)
		}
		st.Pipelines[Status(status)] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Stats{}, fmt.Errorf("stats: pipelines: %w", err)
	}

	rows, err = s.pool.Query(ctx, `
		SELECT status, failure_reason, count(*) FROM ci_svc.jobs
		WHERE status IN ('success', 'failed', 'canceled', 'skipped')
		GROUP BY status, failure_reason`)
	if err != nil {
		return Stats{}, fmt.Errorf("stats: jobs: %w", err)
	}
	for rows.Next() {
		var status, reason string
		var n int64
		if err := rows.Scan(&status, &reason, &n); err != nil {
			rows.Close()
			return Stats{}, fmt.Errorf("stats: jobs: %w", err)
		}
		st.JobsFinished[FinishedKey{Status: JobStatus(status), Reason: FailureReason(reason)}] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Stats{}, fmt.Errorf("stats: jobs: %w", err)
	}

	if st.JobDuration, err = s.histogram(ctx, jobDurationSQL, JobDurationBounds); err != nil {
		return Stats{}, fmt.Errorf("stats: job duration: %w", err)
	}
	if st.QueueWait, err = s.histogram(ctx, queueWaitSQL, QueueWaitBounds); err != nil {
		return Stats{}, fmt.Errorf("stats: queue wait: %w", err)
	}

	err = s.pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM ci_svc.inbox WHERE processed_at IS NULL),
		       (SELECT count(*) FROM ci_svc.outbox WHERE published_at IS NULL)`).
		Scan(&st.InboxPending, &st.OutboxPending)
	if err != nil {
		return Stats{}, fmt.Errorf("stats: events: %w", err)
	}
	return st, nil
}

func (s *Service) histogram(ctx context.Context, query string, bounds []float64) (Histogram, error) {
	h := Histogram{Bounds: bounds}
	var count int64
	counts := make([]int64, len(bounds))
	dst := make([]any, 0, 2+len(bounds))
	dst = append(dst, &count, &h.Sum)
	for i := range counts {
		dst = append(dst, &counts[i])
	}
	if err := s.pool.QueryRow(ctx, query).Scan(dst...); err != nil {
		return Histogram{}, err
	}
	h.Count = uint64(max(count, 0))
	h.Buckets = make([]uint64, len(bounds))
	for i, n := range counts {
		h.Buckets[i] = uint64(max(n, 0))
	}
	return h, nil
}
