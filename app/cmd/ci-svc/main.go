// Command ci-svc is git2's CI service: it turns pushes into pipelines,
// queues their jobs for runners, and keeps their status, logs and secrets.
//
// Usage:
//
//	ci-svc [serve]              run the service
//	ci-svc health               exit 0 if the service on this host is serving
//	                            (-service postgres|redis|bucket: if that dependency answers)
//	ci-svc registration-token   print a one-time runner registration token
//
// health is for container health checks in images without a shell: it
// asks the standard gRPC health service on GIT2_CISVC_GRPC_ADDR's port at
// 127.0.0.1, and needs no other variable.
//
// Configuration comes from environment variables; see package config. The
// database schema comes from the git2 repo's migrations: ci-svc checks
// that it is there but never changes it.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	eventsv1 "github.com/git2-project/git2-codeplane/gen/go/events/v1"
	gitv1 "github.com/git2-project/git2-codeplane/gen/go/git/v1"

	"github.com/git2-project/git2-runner/app/internal/cisvc/artifacts"
	cisvcblob "github.com/git2-project/git2-runner/app/internal/cisvc/blob"
	"github.com/git2-project/git2-runner/app/internal/cisvc/config"
	"github.com/git2-project/git2-runner/app/internal/cisvc/db"
	"github.com/git2-project/git2-runner/app/internal/cisvc/inbox"
	"github.com/git2-project/git2-runner/app/internal/cisvc/metrics"
	"github.com/git2-project/git2-runner/app/internal/cisvc/notify"
	"github.com/git2-project/git2-runner/app/internal/cisvc/pipeline"
	"github.com/git2-project/git2-runner/app/internal/cisvc/probe"
	"github.com/git2-project/git2-runner/app/internal/cisvc/ratelimit"
	"github.com/git2-project/git2-runner/app/internal/cisvc/relay"
	"github.com/git2-project/git2-runner/app/internal/cisvc/runners"
	"github.com/git2-project/git2-runner/app/internal/cisvc/secretbox"
	"github.com/git2-project/git2-runner/app/internal/cisvc/secrets"
	"github.com/git2-project/git2-runner/app/internal/cisvc/server"
	"github.com/git2-project/git2-runner/app/internal/cisvc/source"
)

const (
	// shutdownTimeout is how long in-flight RPCs get to finish on SIGTERM.
	shutdownTimeout = 20 * time.Second
	// reapEvery is how often expired job leases are looked for.
	reapEvery = 15 * time.Second
	// probeEvery is how often PostgreSQL, Redis and the bucket are checked
	// for the health report (FR-07); probeTimeout bounds one check.
	probeEvery   = 10 * time.Second
	probeTimeout = 2 * time.Second
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if len(args) > 0 && args[0] == "health" {
		return healthCommand(args[1:], os.Stderr)
	}
	if len(args) > 0 && args[0] == "registration-token" {
		return tokenCommand(args[1:], os.Stdout, os.Stderr)
	}
	if len(args) > 0 && args[0] != "serve" {
		log.Error("unknown command", slog.String("command", args[0]), slog.String("usage", "ci-svc [serve|health|registration-token]"))
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		log.Error("invalid configuration", slog.String("err", err.Error()))
		return 1
	}
	log = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, log, cfg); err != nil {
		log.Error("ci-svc failed", slog.String("err", err.Error()))
		return 1
	}
	return 0
}

// serve runs the startup checks, then serves both ports until ctx is
// canceled.
func serve(ctx context.Context, log *slog.Logger, cfg config.Config) error {
	pool, err := db.Open(ctx, cfg.PostgresDSN, cfg.PostgresMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.CheckSchema(ctx, pool); err != nil {
		return err
	}

	box, err := secretbox.New(cfg.SecretsKey)
	if err != nil {
		return fmt.Errorf("secrets key: %w", err)
	}
	secretSvc := secrets.NewService(pool, box)
	if err := secretSvc.CheckKey(ctx); err != nil {
		return err
	}
	log.Info("database ready", slog.String("secrets_key_id", box.KeyID()))

	rdb := openRedis(ctx, log, cfg)
	if rdb != nil {
		defer func() { _ = rdb.Close() }()
	}
	hub := notify.New(rdb, log)
	go hub.Run(ctx)

	// src reads .git2-ci.yml for pipelines and whole commits for job
	// workspaces (GetJobSource).
	var src interface {
		source.Source
		source.Archiver
	} = source.Unavailable{}
	switch {
	case cfg.DevConfigDir != "":
		src = source.Dir{Root: cfg.DevConfigDir}
		log.Warn("dev mode: reading .git2-ci.yml and job files from a local directory", slog.String("dir", cfg.DevConfigDir))
	case cfg.GitSvcAddr != "":
		// git-svc is reached on the instance network, like the gateway
		// reaches it. The connection is lazy: git-svc being down only
		// delays pipelines (UNAVAILABLE, retried), it never stops ci-svc.
		conn, err := grpc.NewClient(cfg.GitSvcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return fmt.Errorf("git-svc client: %w", err)
		}
		defer func() { _ = conn.Close() }()
		src = source.GitSvc{Client: gitv1.NewCommitServiceClient(conn)}
		log.Info("reading .git2-ci.yml from git-svc", slog.String("addr", cfg.GitSvcAddr))
	default:
		log.Warn("GIT_SVC_GRPC_ADDR is not set: pushes cannot start pipelines")
	}
	pipelines := pipeline.NewService(pool, src, secretSvc, hub, log, pipeline.DefaultOptions())
	go pipelines.RunReaper(ctx, reapEvery)
	// Pushes arrive through events.v1.EventSink and are turned into
	// pipelines by the inbox worker (ADR 0010).
	inboxSvc := inbox.NewService(pool, pipelines, hub, log, inbox.DefaultOptions())
	go inboxSvc.Run(ctx)
	// Our own events leave ci_svc.outbox the same way (ADR 0010, point 5).
	// The deferred stop runs before the pool closes.
	stopRelay, err := startRelay(ctx, log, cfg.EventSinks, relay.NewPGStore(pool))
	if err != nil {
		return err
	}
	defer stopRelay()
	// Delivered events leave the outbox after a week, as handled ones leave
	// the inbox.
	go relay.RunPruner(ctx, pool, log, relay.KeepPublished)

	// Artifacts go to the instance bucket under "ci/" (A-06). Without a
	// bucket, or before git2's migration 013 is applied, jobs keep none
	// and their runners are told so; nothing else depends on them.
	hasArtifacts, err := db.HasTable(ctx, pool, db.OptionalTables[0])
	if err != nil {
		return err
	}
	var (
		artifactSvc *artifacts.Service
		bucket      *cisvcblob.Bucket
	)
	switch {
	case !hasArtifacts:
		log.Warn("table ci_svc.artifacts is missing: jobs keep no artifacts until git2's migration 013 is applied and ci-svc restarts")
	case cfg.BucketURL == "":
		log.Warn("GIT2_CISVC_BUCKET_URL is not set: jobs keep no artifacts")
		artifactSvc = artifacts.NewService(pool, nil, cfg.ArtifactMaxBytes, log)
		go artifactSvc.RunExpiry(ctx, time.Hour)
	default:
		bucket, err = cisvcblob.Open(ctx, cfg.BucketURL)
		if err != nil {
			return err
		}
		defer func() { _ = bucket.Close() }()
		log.Info("artifacts kept in the bucket", slog.String("prefix", cisvcblob.Prefix),
			slog.Int64("max_mb", cfg.ArtifactMaxBytes>>20))
		artifactSvc = artifacts.NewService(pool, bucket, cfg.ArtifactMaxBytes, log)
		go artifactSvc.RunExpiry(ctx, time.Hour)
	}

	// The dependencies are checked every probeEvery for the health report
	// and the metrics. A dependency that is down never stops ci-svc.
	var internal *server.Server
	prober := probe.New(dependencyChecks(pool, rdb, bucket), probeTimeout, log, func(name string, up bool) {
		if internal != nil {
			internal.SetDependency(name, up)
		}
	})
	stats := func(ctx context.Context) (pipeline.Stats, error) { return pipelines.Stats(ctx, runners.OnlineWindow) }
	mtr := metrics.New(stats, prober.Snapshot, log)

	deps := server.Deps{
		Pipelines:     pipelines,
		Runners:       runners.NewService(pool),
		Secrets:       secretSvc,
		Inbox:         inboxSvc,
		RegisterLimit: ratelimit.New(rdb, "register", 10, time.Minute),
		Source:        src,
		SourceMax:     cfg.SourceMaxBytes,
		Artifacts:     artifactSvc,
		Metrics:       mtr,
		Log:           log,
	}
	var tlsConfig *tls.Config
	if cfg.RunnerTLSCert != "" {
		cert, err := tls.LoadX509KeyPair(cfg.RunnerTLSCert, cfg.RunnerTLSKey)
		if err != nil {
			return fmt.Errorf("load runner TLS certificate: %w", err)
		}
		tlsConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	} else {
		log.Warn("runner port without TLS: use it only in development or behind a proxy that terminates TLS")
	}

	internal = server.NewInternal(deps, cfg.Dev)
	runnerSrv := server.NewRunner(deps, tlsConfig)
	// The first results before serving, so the health service and the
	// report are complete from the first request on. onChange reports
	// each dependency's first result to the health service.
	prober.CheckNow(ctx)
	go prober.Run(ctx, probeEvery)
	lc := &net.ListenConfig{}
	internalLis, err := lc.Listen(ctx, "tcp", cfg.GRPCAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.GRPCAddr, err)
	}
	runnerLis, err := lc.Listen(ctx, "tcp", cfg.RunnerAddr)
	if err != nil {
		_ = internalLis.Close()
		return fmt.Errorf("listen on %s: %w", cfg.RunnerAddr, err)
	}
	log.Info("serving gRPC",
		slog.String("internal_addr", internalLis.Addr().String()),
		slog.String("runner_addr", runnerLis.Addr().String()),
		slog.Bool("runner_tls", tlsConfig != nil),
		slog.Bool("redis", rdb != nil),
		slog.Bool("dev", cfg.Dev))

	metricsSrv, err := startMetrics(ctx, log, cfg.MetricsAddr, mtr.Handler(prober))
	if err != nil {
		_ = internalLis.Close()
		_ = runnerLis.Close()
		return err
	}

	served := make(chan error, 2)
	go func() { served <- internal.Serve(internalLis) }()
	go func() { served <- runnerSrv.Serve(runnerLis) }()
	var serveErr error
	select {
	case err := <-served:
		serveErr = fmt.Errorf("gRPC server stopped: %w", err)
	case <-ctx.Done():
	}

	log.Info("shutting down", slog.String("timeout", shutdownTimeout.String()))
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	runnerSrv.Shutdown(shutdownCtx)
	internal.Shutdown(shutdownCtx)
	if metricsSrv != nil {
		_ = metricsSrv.Shutdown(shutdownCtx)
	}
	log.Info("stopped")
	return serveErr
}

// dependencyChecks are the checks of the health report: PostgreSQL always,
// Redis and the bucket when they are configured.
func dependencyChecks(pool interface{ Ping(context.Context) error }, rdb *redis.Client, bucket *cisvcblob.Bucket) []probe.Check {
	checks := []probe.Check{{Name: probe.Postgres, Probe: pool.Ping}}
	if rdb != nil {
		checks = append(checks, probe.Check{Name: probe.Redis, Probe: func(ctx context.Context) error {
			return rdb.Ping(ctx).Err()
		}})
	}
	if bucket != nil {
		// It reads ci/.healthz and never lists: credentials limited to ci/*
		// have no s3:ListBucket.
		checks = append(checks, probe.Check{Name: probe.Bucket, Probe: func(ctx context.Context) error {
			return cisvcblob.Check(ctx, bucket)
		}})
	}
	return checks
}

// startMetrics serves /metrics and /healthz on addr over plain HTTP, for
// Prometheus and the console's health dashboard on the instance network.
// An empty addr turns it off and returns a nil server.
func startMetrics(ctx context.Context, log *slog.Logger, addr string, h http.Handler) (*http.Server, error) {
	if addr == "" {
		log.Info("metrics port off", slog.String("variable", config.EnvMetricsAddr))
		return nil, nil
	}
	lis, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", addr, err)
	}
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	go func() {
		if err := srv.Serve(lis); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics port stopped", slog.String("err", err.Error()))
		}
	}()
	log.Info("serving /metrics and /healthz", slog.String("metrics_addr", lis.Addr().String()))
	return srv, nil
}

// startRelay starts the outbox relay when subscribers are configured. The
// returned stop waits for the relay to finish its pass, so what it
// delivered is marked, and closes its connections. Without sinks the relay
// does not run and events wait in the outbox. Every replica runs a relay;
// they claim disjoint rows.
func startRelay(ctx context.Context, log *slog.Logger, sinks []config.EventSink, store relay.Store) (stop func(), err error) {
	if len(sinks) == 0 {
		log.Info("event relay off: no subscribers configured; events wait in the outbox",
			slog.String("variable", config.EnvEventSinks))
		return func() {}, nil
	}
	var conns []*grpc.ClientConn
	closeAll := func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}
	subs := make([]relay.Subscriber, 0, len(sinks))
	names := make([]string, 0, len(sinks))
	for _, s := range sinks {
		// Plain gRPC: subscribers are reachable only on the instance
		// network, like ci-svc's internal port. NewClient connects on
		// first use.
		conn, err := grpc.NewClient(s.Addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			closeAll()
			return nil, fmt.Errorf("event subscriber %s: %w", s.Addr, err)
		}
		conns = append(conns, conn)
		subs = append(subs, relay.Subscriber{Name: s.Addr, Types: s.Types, Client: eventsv1.NewEventSinkClient(conn)})
		names = append(names, s.Addr)
	}
	r, err := relay.New(relay.Options{Store: store, Subscribers: subs, Log: log})
	if err != nil {
		closeAll()
		return nil, err
	}
	relayCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(relayCtx)
	}()
	log.Info("event relay started", slog.Any("subscribers", names))
	return func() {
		cancel()
		<-done
		closeAll()
		log.Info("event relay stopped")
	}, nil
}

// openRedis connects to the shared Redis. ci-svc works without it, only
// slower, so a missing or unreachable Redis is a warning, not an error;
// go-redis keeps reconnecting in the background.
func openRedis(ctx context.Context, log *slog.Logger, cfg config.Config) *redis.Client {
	if cfg.RedisAddr == "" {
		log.Warn("REDIS_ADDR is not set: wake-ups only reach this replica; run one replica or set REDIS_ADDR")
		return nil
	}
	rdb := redis.NewClient(notify.RedisOptions(cfg.RedisAddr, cfg.RedisPassword))
	pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := rdb.Ping(pingCtx).Err(); err != nil {
		log.Warn("redis is not reachable; falling back to polling until it is", slog.String("err", err.Error()))
	}
	return rdb
}
