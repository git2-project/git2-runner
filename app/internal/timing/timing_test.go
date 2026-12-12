//go:build timing

// Package timing measures NFR-13 (a queued job starts on an idle runner
// within 5 s) and NFR-14's ci-svc part (a log line reaches a StreamJobLog
// follower within 2 s) against a running ci-svc with one idle runner.
// It is not part of any test run: it needs a live instance, and it runs
// for about two minutes. How to run it, and the results, are in
// docs/reports/test-evidence/timing.md.
//
// Run it where the job containers' clock is: on the Docker host, so the
// timestamps a job prints and the times lines arrive share one clock.
package timing

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	civ1 "github.com/git2-project/git2-runner/app/gen/go/ci/v1"
)

// Environment of a run. TIMING_START_REPO and TIMING_LOG_REPO are
// repository directories under ci-svc's GIT2_CISVC_DEV_CONFIG_DIR.
const (
	envAddr      = "TIMING_CISVC_ADDR"    // internal port, host:port
	envMetrics   = "TIMING_METRICS_URL"   // http://host:9092/metrics
	envDSN       = "TIMING_POSTGRES_DSN"  // ci-svc's database, to read job times
	envStartRepo = "TIMING_START_REPO"    // one job that echoes and exits
	envLogRepo   = "TIMING_LOG_REPO"      // one job that prints "tick <unix time>" every second
	envRuns      = "TIMING_PIPELINES"     // how many pipelines for NFR-13, 20 by default
	idleGap      = 2 * time.Second        // between pipelines, so the runner is idle again
	runTimeout   = 3 * time.Minute        // per pipeline
	nfr13Limit   = 5 * time.Second        // NFR-13
	nfr14Limit   = 2 * time.Second        // NFR-14
	finishedPoll = 200 * time.Millisecond // GetPipeline while waiting
)

func need(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Skipf("%s is not set; see docs/reports/test-evidence/timing.md", name)
	}
	return v
}

func pipelines(t *testing.T) civ1.PipelineServiceClient {
	t.Helper()
	cc, err := grpc.NewClient(need(t, envAddr), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cc.Close() })
	return civ1.NewPipelineServiceClient(cc)
}

func trigger(t *testing.T, ps civ1.PipelineServiceClient, repo string) *civ1.Pipeline {
	t.Helper()
	sha := make([]byte, 20)
	_, _ = rand.Read(sha)
	resp, err := ps.TriggerPipeline(t.Context(), &civ1.TriggerPipelineRequest{
		RepositoryId: repo, Ref: "refs/heads/main", CommitSha: hex.EncodeToString(sha),
		Trigger: civ1.PipelineTrigger_PIPELINE_TRIGGER_MANUAL, IdempotencyKey: "timing-" + uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("TriggerPipeline: %v", err)
	}
	return resp.GetPipeline()
}

func waitFinished(t *testing.T, ps civ1.PipelineServiceClient, id string) *civ1.Pipeline {
	t.Helper()
	deadline := time.Now().Add(runTimeout)
	for {
		resp, err := ps.GetPipeline(t.Context(), &civ1.GetPipelineRequest{Id: id})
		if err != nil {
			t.Fatalf("GetPipeline: %v", err)
		}
		switch p := resp.GetPipeline(); p.GetStatus() {
		case civ1.PipelineStatus_PIPELINE_STATUS_SUCCESS:
			return p
		case civ1.PipelineStatus_PIPELINE_STATUS_FAILED, civ1.PipelineStatus_PIPELINE_STATUS_CANCELED:
			t.Fatalf("pipeline %s ended %v: %s", id, p.GetStatus(), p.GetErrorMessage())
		}
		if time.Now().After(deadline) {
			t.Fatalf("pipeline %s did not finish in %v", id, runTimeout)
		}
		time.Sleep(finishedPoll)
	}
}

// summary is p50, p95 and max of durations, nearest rank.
func summary(d []time.Duration) (p50, p95, maxD time.Duration) {
	s := slices.Clone(d)
	slices.Sort(s)
	rank := func(p float64) time.Duration {
		i := int(math.Ceil(p*float64(len(s)))) - 1
		return s[max(i, 0)]
	}
	return rank(0.50), rank(0.95), s[len(s)-1]
}

// TestJobStartLatency is NFR-13: pipelines one after another, each with
// one job, on one idle runner. The wait is the job's started_at minus its
// queued_at in ci_svc.jobs.
func TestJobStartLatency(t *testing.T) {
	ps := pipelines(t)
	repo := need(t, envStartRepo)
	pool, err := pxpool(t)
	if err != nil {
		t.Fatal(err)
	}
	runs := 20
	if v := os.Getenv(envRuns); v != "" {
		if runs, err = strconv.Atoi(v); err != nil || runs < 1 {
			t.Fatalf("%s=%q: want a positive number", envRuns, v)
		}
	}

	// started_at is when a runner leased the job. The second number also
	// counts the container's start: until the job's own output ("started",
	// after the echoed command) was stored, with the runner's log flush.
	var waits, outputs []time.Duration
	for i := range runs {
		time.Sleep(idleGap)
		p := waitFinished(t, ps, trigger(t, ps, repo).GetId())
		var leased, output float64
		if err := pool.QueryRow(t.Context(), `
			SELECT extract(epoch FROM j.started_at - j.queued_at)::float8,
			       extract(epoch FROM (SELECT min(c.created_at) FROM ci_svc.job_log_chunks c
			                           WHERE c.job_id = j.id AND position('\x0a73746172746564'::bytea IN c.data) > 0)
			                          - j.queued_at)::float8
			FROM ci_svc.jobs j WHERE j.pipeline_id = $1`, p.GetId()).Scan(&leased, &output); err != nil {
			t.Fatalf("job times of pipeline %s: %v", p.GetId(), err)
		}
		w, o := time.Duration(leased*float64(time.Second)), time.Duration(output*float64(time.Second))
		waits, outputs = append(waits, w), append(outputs, o)
		t.Logf("pipeline %2d: queued to started %v, to its output stored %v", i+1, w.Round(time.Millisecond), o.Round(time.Millisecond))
	}
	p50, p95, maxW := summary(waits)
	t.Logf("NFR-13 over %d jobs, queued to started (leased): p50 %v, p95 %v, max %v (limit %v)", len(waits),
		p50.Round(time.Millisecond), p95.Round(time.Millisecond), maxW.Round(time.Millisecond), nfr13Limit)
	o50, o95, oMax := summary(outputs)
	t.Logf("queued to the job's first output stored (container start and log flush included): p50 %v, p95 %v, max %v",
		o50.Round(time.Millisecond), o95.Round(time.Millisecond), oMax.Round(time.Millisecond))
	if url := os.Getenv(envMetrics); url != "" {
		t.Logf("git2_ci_job_queue_wait_seconds from %s:\n%s", url, scrape(t, url, "git2_ci_job_queue_wait_seconds"))
	}
	if maxW > nfr13Limit {
		t.Errorf("a job waited %v to start, over NFR-13's %v", maxW, nfr13Limit)
	}
}

// TestLiveLogLatency is NFR-14 up to ci-svc: a job prints "tick <unix
// time>" every second, and a StreamJobLog follower notes when each line
// arrives. The delay goes through the runner's log shipping, AppendLog,
// storage and the follower's wake-up.
func TestLiveLogLatency(t *testing.T) {
	ps := pipelines(t)
	repo := need(t, envLogRepo)
	time.Sleep(idleGap)
	p := trigger(t, ps, repo)

	// The job exists once the pipeline does; follow its log from the start.
	var jobID string
	deadline := time.Now().Add(runTimeout)
	for jobID == "" {
		resp, err := ps.GetPipeline(t.Context(), &civ1.GetPipelineRequest{Id: p.GetId()})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range resp.GetPipeline().GetStages() {
			for _, j := range s.GetJobs() {
				jobID = j.GetId()
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the pipeline has no job")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), runTimeout)
	defer cancel()
	stream, err := ps.StreamJobLog(ctx, &civ1.StreamJobLogRequest{JobId: jobID, Follow: true})
	if err != nil {
		t.Fatal(err)
	}

	var delays []time.Duration
	var partial string
	for {
		msg, err := stream.Recv()
		if err != nil {
			break // io.EOF when the job has finished
		}
		arrived := time.Now()
		text := partial + string(msg.GetData())
		lines := strings.Split(text, "\n")
		partial = lines[len(lines)-1]
		for _, line := range lines[:len(lines)-1] {
			ts, ok := strings.CutPrefix(strings.TrimSpace(line), "tick ")
			if !ok {
				continue
			}
			printed, err := strconv.ParseFloat(ts, 64)
			if err != nil {
				continue
			}
			sec, frac := math.Modf(printed)
			delays = append(delays, arrived.Sub(time.Unix(int64(sec), int64(frac*1e9))))
		}
	}
	waitFinished(t, ps, p.GetId())
	if len(delays) == 0 {
		t.Fatal("no tick lines arrived")
	}
	p50, p95, maxD := summary(delays)
	t.Logf("NFR-14 (to a StreamJobLog follower) over %d lines: p50 %v, p95 %v, max %v (limit %v)", len(delays),
		p50.Round(time.Millisecond), p95.Round(time.Millisecond), maxD.Round(time.Millisecond), nfr14Limit)
	if maxD > nfr14Limit {
		t.Errorf("a log line took %v to arrive, over NFR-14's %v", maxD, nfr14Limit)
	}
}

func pxpool(t *testing.T) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(t.Context(), need(t, envDSN))
	if err == nil {
		t.Cleanup(pool.Close)
	}
	return pool, err
}

// scrape returns the lines of metric name from a Prometheus endpoint. url
// is the operator's own ci-svc, from TIMING_METRICS_URL.
func scrape(t *testing.T, url, name string) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil) //nolint:gosec // the operator's own endpoint

	if err != nil {
		return err.Error()
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // the operator's own endpoint
	if err != nil {
		return err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	var out strings.Builder
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), name) {
			fmt.Fprintln(&out, sc.Text())
		}
	}
	return out.String()
}
