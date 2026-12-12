// Package config loads ci-svc's configuration from environment variables.
//
// The database and Redis variables (POSTGRES_DSN, POSTGRES_MAX_CONNS,
// REDIS_ADDR, REDIS_PASSWORD) have the same names and rules as in the git2
// repo, so one .env works for every service. ci-svc's own variables start
// with GIT2_CISVC_; the secrets key is GIT2_CI_SECRETS_KEY.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/git2-project/git2-runner/app/internal/cisvc/outbox"
	"github.com/git2-project/git2-runner/app/internal/cisvc/secretbox"
)

// Environment variable names read by Load.
const (
	EnvPostgresDSN      = "POSTGRES_DSN"
	EnvPostgresMaxConns = "POSTGRES_MAX_CONNS"
	EnvRedisAddr        = "REDIS_ADDR"
	EnvRedisPassword    = "REDIS_PASSWORD"
	EnvSecretsKey       = "GIT2_CI_SECRETS_KEY" //nolint:gosec // the variable's name, not a credential
	EnvGRPCAddr         = "GIT2_CISVC_GRPC_ADDR"
	EnvRunnerAddr       = "GIT2_CISVC_RUNNER_ADDR"
	EnvRunnerTLSCert    = "GIT2_CISVC_RUNNER_TLS_CERT"
	EnvRunnerTLSKey     = "GIT2_CISVC_RUNNER_TLS_KEY"
	EnvDev              = "GIT2_CISVC_DEV"
	EnvDevConfigDir     = "GIT2_CISVC_DEV_CONFIG_DIR"
	EnvLogLevel         = "GIT2_CISVC_LOG_LEVEL"
	EnvSourceMaxMB      = "GIT2_CISVC_SOURCE_MAX_MB"
	EnvEventSinks       = "GIT2_CISVC_EVENT_SINKS"
	EnvBucketURL        = "GIT2_CISVC_BUCKET_URL"
	EnvArtifactMaxMB    = "GIT2_CISVC_ARTIFACT_MAX_MB"
	EnvMetricsAddr      = "GIT2_CISVC_METRICS_ADDR"

	// EnvGitSvcAddr has the same name as in git2's gateway, so one
	// Compose value serves both.
	EnvGitSvcAddr = "GIT_SVC_GRPC_ADDR"
)

// Defaults used when a variable is unset.
const (
	DefaultGRPCAddr   = ":9090"
	DefaultRunnerAddr = ":9091"
	// DefaultMetricsAddr serves /metrics and /healthz over plain HTTP.
	// MetricsOff turns it off.
	DefaultMetricsAddr      = ":9092"
	MetricsOff              = "off"
	DefaultPostgresMaxConns = 10
	// DefaultSourceMaxMB caps the archive of a job's commit (GetJobSource).
	DefaultSourceMaxMB = 256
	// maxSourceMB is the largest value EnvSourceMaxMB accepts (10 GiB).
	maxSourceMB = 10240
	// DefaultArtifactMaxMB caps one job's artifacts (UploadArtifact). It
	// matches the largest download Dash serves (git2#83), so an artifact
	// nobody could download fails its job instead of being stored.
	DefaultArtifactMaxMB = 10
	// maxArtifactMB is the largest value EnvArtifactMaxMB accepts (10 GiB).
	maxArtifactMB = 10240
)

// Config is the validated runtime configuration of ci-svc. PostgresDSN,
// RedisPassword and SecretsKey are secrets and must never be logged.
type Config struct {
	PostgresDSN      string
	PostgresMaxConns int32
	// RedisAddr is empty when ci-svc runs without Redis (one replica only).
	RedisAddr     string
	RedisPassword string
	// SecretsKey is the 32-byte AES key for CI secrets.
	SecretsKey []byte
	// GRPCAddr is the internal port; RunnerAddr the port for runners.
	GRPCAddr   string
	RunnerAddr string
	// MetricsAddr serves /metrics and /healthz; empty when turned off.
	MetricsAddr string
	// RunnerTLSCert and RunnerTLSKey are PEM files for the runner port.
	// Both empty means plaintext, for development or behind a TLS proxy.
	RunnerTLSCert string
	RunnerTLSKey  string
	// Dev enables developer-only features: gRPC reflection and
	// DevConfigDir.
	Dev bool
	// DevConfigDir, if set, is where ci-svc reads .git2-ci.yml files
	// instead of git-svc: <dir>/<repository_id>/.git2-ci.yml.
	DevConfigDir string
	// GitSvcAddr is git-svc's gRPC address, host:port, where ci-svc reads
	// .git2-ci.yml at a pushed commit. Empty: pushes cannot start
	// pipelines (except with DevConfigDir).
	GitSvcAddr string
	// SourceMaxBytes caps the archive of a job's commit that ci-svc
	// streams to a runner. A larger commit fails its job.
	SourceMaxBytes int64
	// BucketURL is the instance bucket, as a gocloud.dev URL (file:// or
	// s3://). ci-svc uses only its "ci/" prefix. Empty: no artifacts.
	BucketURL string
	// ArtifactMaxBytes caps one job's artifacts.
	ArtifactMaxBytes int64
	// EventSinks are the services the outbox relay delivers to (ADR 0010).
	// Empty means the relay does not run and events wait in the outbox.
	EventSinks []EventSink
	LogLevel   slog.Level
}

// EventSink is one consumer of ci-svc's events: a service that serves
// events.v1.EventSink.
type EventSink struct {
	// Addr is the consumer's gRPC address, host:port.
	Addr string
	// Types are the event types it receives, full protobuf names such as
	// "ci.v1.PipelineFinished". Each one is an event ci-svc writes.
	Types []string
}

// Load reads and validates the configuration from the process environment.
func Load() (Config, error) {
	return parse(os.LookupEnv)
}

// parse builds a Config from lookup. It reports every invalid or missing
// variable at once, so an operator can fix them in one go. Error messages
// never contain secret values.
func parse(lookup func(string) (string, bool)) (Config, error) {
	cfg := Config{
		GRPCAddr:         DefaultGRPCAddr,
		RunnerAddr:       DefaultRunnerAddr,
		MetricsAddr:      DefaultMetricsAddr,
		PostgresMaxConns: DefaultPostgresMaxConns,
		SourceMaxBytes:   DefaultSourceMaxMB << 20,
		ArtifactMaxBytes: DefaultArtifactMaxMB << 20,
		LogLevel:         slog.LevelInfo,
	}
	get := func(name string) string {
		v, _ := lookup(name)
		return v
	}
	var errs []error

	if cfg.PostgresDSN = get(EnvPostgresDSN); cfg.PostgresDSN == "" {
		errs = append(errs, fmt.Errorf("%s: required", EnvPostgresDSN))
	}
	if v := get(EnvPostgresMaxConns); v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil || n < 1 || n > 1000 {
			errs = append(errs, fmt.Errorf("%s: must be a number from 1 to 1000, got %q", EnvPostgresMaxConns, v))
		} else {
			cfg.PostgresMaxConns = int32(n)
		}
	}

	cfg.RedisAddr = get(EnvRedisAddr)
	cfg.RedisPassword = get(EnvRedisPassword)
	if cfg.RedisAddr != "" {
		if _, _, err := net.SplitHostPort(cfg.RedisAddr); err != nil {
			errs = append(errs, fmt.Errorf("%s: must be host:port", EnvRedisAddr))
		}
	}

	if v := get(EnvSecretsKey); v == "" {
		errs = append(errs, fmt.Errorf("%s: required; create one with `openssl rand -base64 32` and keep it with the instance's other secrets", EnvSecretsKey))
	} else if key, err := secretbox.ParseKey(v); err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", EnvSecretsKey, err))
	} else {
		cfg.SecretsKey = key
	}

	for _, a := range []struct {
		name string
		dst  *string
	}{{EnvGRPCAddr, &cfg.GRPCAddr}, {EnvRunnerAddr, &cfg.RunnerAddr}} {
		if v := get(a.name); v != "" {
			*a.dst = v
		}
		if _, _, err := net.SplitHostPort(*a.dst); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.name, err))
		}
	}
	switch v := get(EnvMetricsAddr); v {
	case "":
	case MetricsOff:
		cfg.MetricsAddr = ""
	default:
		if _, _, err := net.SplitHostPort(v); err != nil {
			errs = append(errs, fmt.Errorf("%s: must be host:port or %q: %w", EnvMetricsAddr, MetricsOff, err))
		}
		cfg.MetricsAddr = v
	}

	cfg.RunnerTLSCert, cfg.RunnerTLSKey = get(EnvRunnerTLSCert), get(EnvRunnerTLSKey)
	if (cfg.RunnerTLSCert == "") != (cfg.RunnerTLSKey == "") {
		errs = append(errs, fmt.Errorf("%s and %s: set both or neither", EnvRunnerTLSCert, EnvRunnerTLSKey))
	}

	if v := get(EnvDev); v != "" {
		dev, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: must be a boolean, got %q", EnvDev, v))
		}
		cfg.Dev = dev
	}
	if v := get(EnvDevConfigDir); v != "" {
		switch {
		case !cfg.Dev:
			errs = append(errs, fmt.Errorf("%s: only allowed with %s=true", EnvDevConfigDir, EnvDev))
		case !filepath.IsAbs(v):
			errs = append(errs, fmt.Errorf("%s: must be an absolute path, got %q", EnvDevConfigDir, v))
		default:
			cfg.DevConfigDir = filepath.Clean(v)
		}
	}

	if cfg.GitSvcAddr = get(EnvGitSvcAddr); cfg.GitSvcAddr != "" {
		if _, _, err := net.SplitHostPort(cfg.GitSvcAddr); err != nil {
			errs = append(errs, fmt.Errorf("%s: must be host:port", EnvGitSvcAddr))
		}
		if cfg.DevConfigDir != "" {
			errs = append(errs, fmt.Errorf("%s and %s: set only one; both say where .git2-ci.yml comes from", EnvGitSvcAddr, EnvDevConfigDir))
		}
	}

	if v := get(EnvSourceMaxMB); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 || n > maxSourceMB {
			errs = append(errs, fmt.Errorf("%s: must be a number of MiB from 1 to %d, got %q", EnvSourceMaxMB, maxSourceMB, v))
		} else {
			cfg.SourceMaxBytes = n << 20
		}
	}

	if v := get(EnvBucketURL); v != "" {
		if !strings.HasPrefix(v, "file://") && !strings.HasPrefix(v, "s3://") {
			// The value is not quoted: an S3 URL may name internal hosts.
			errs = append(errs, fmt.Errorf("%s: must start with file:// or s3://", EnvBucketURL))
		}
		cfg.BucketURL = v
	}
	if v := get(EnvArtifactMaxMB); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 || n > maxArtifactMB {
			errs = append(errs, fmt.Errorf("%s: must be a number of MiB from 1 to %d, got %q", EnvArtifactMaxMB, maxArtifactMB, v))
		} else {
			cfg.ArtifactMaxBytes = n << 20
		}
	}

	if v := get(EnvEventSinks); strings.TrimSpace(v) != "" {
		sinks, err := parseEventSinks(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", EnvEventSinks, err))
		}
		cfg.EventSinks = sinks
	}

	if v := get(EnvLogLevel); v != "" {
		if err := cfg.LogLevel.UnmarshalText([]byte(v)); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", EnvLogLevel, err))
		}
	}
	return cfg, errors.Join(errs...)
}

// parseEventSinks reads a comma-separated list of consumers, each
// "host:port=type|type", for example
//
//	dash-api:9090=ci.v1.PipelineFinished|ci.v1.JobFinished
//
// It is git-svc's format (GIT2_GITSVC_EVENT_SINKS). Every problem is
// reported, not only the first.
func parseEventSinks(v string) ([]EventSink, error) {
	known := outbox.EventTypes()
	var sinks []EventSink
	var errs []error
	seen := map[string]bool{}
	for entry := range strings.SplitSeq(v, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		addr, types, ok := strings.Cut(entry, "=")
		addr = strings.TrimSpace(addr)
		if !ok {
			errs = append(errs, fmt.Errorf("%q: want host:port=type|type", entry))
			continue
		}
		if _, _, err := net.SplitHostPort(addr); err != nil {
			errs = append(errs, fmt.Errorf("%q: %w", entry, err))
			continue
		}
		if seen[addr] {
			errs = append(errs, fmt.Errorf("%s is listed twice", addr))
			continue
		}
		seen[addr] = true

		sink := EventSink{Addr: addr}
		for t := range strings.SplitSeq(types, "|") {
			t = strings.TrimSpace(t)
			switch {
			case t == "":
				errs = append(errs, fmt.Errorf("%s: empty event type", addr))
			case !slices.Contains(known, t):
				errs = append(errs, fmt.Errorf("%s: unknown event type %q (ci-svc writes %s)", addr, t, strings.Join(known, ", ")))
			case slices.Contains(sink.Types, t):
				errs = append(errs, fmt.Errorf("%s: %s is listed twice", addr, t))
			default:
				sink.Types = append(sink.Types, t)
			}
		}
		sinks = append(sinks, sink)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return sinks, nil
}
