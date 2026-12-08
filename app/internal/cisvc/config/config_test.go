package config

import (
	"crypto/rand"
	"encoding/base64"
	"path/filepath"
	"strings"
	"testing"
)

func lookup(env map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := env[k]; return v, ok }
}

func TestParse(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	encoded := base64.StdEncoding.EncodeToString(key)

	cfg, err := parse(lookup(map[string]string{
		EnvPostgresDSN: "postgres://x", EnvSecretsKey: encoded, EnvRedisAddr: "redis:6379",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GRPCAddr != ":9090" || cfg.RunnerAddr != ":9091" || cfg.PostgresMaxConns != 10 || len(cfg.SecretsKey) != 32 || cfg.Dev {
		t.Errorf("defaults: %+v", cfg)
	}

	_, err = parse(lookup(map[string]string{
		EnvSecretsKey:       base64.StdEncoding.EncodeToString(key[:31]),
		EnvPostgresMaxConns: "0",
		EnvRunnerTLSCert:    "/cert.pem",
		EnvDevConfigDir:     "/ci",
		EnvRedisAddr:        "no-port",
	}))
	if err == nil {
		t.Fatal("invalid configuration accepted")
	}
	for _, want := range []string{EnvPostgresDSN, EnvSecretsKey, EnvPostgresMaxConns, EnvRunnerTLSKey, EnvDevConfigDir, EnvRedisAddr} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), base64.StdEncoding.EncodeToString(key[:31])) {
		t.Error("the error repeats the secrets key")
	}

	// t.TempDir is absolute on every OS; "/ci" is not absolute on Windows.
	dir := t.TempDir()
	cfg, err = parse(lookup(map[string]string{
		EnvPostgresDSN: "postgres://x", EnvSecretsKey: encoded, EnvDev: "true", EnvDevConfigDir: dir + string(filepath.Separator),
	}))
	if err != nil || cfg.DevConfigDir != dir || cfg.RedisAddr != "" {
		t.Errorf("dev config: %+v %v", cfg, err)
	}
}

func TestParseGitSvcAddr(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	base := map[string]string{EnvPostgresDSN: "postgres://x", EnvSecretsKey: base64.StdEncoding.EncodeToString(key)}
	with := func(kv ...string) map[string]string {
		env := map[string]string{}
		for k, v := range base {
			env[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			env[kv[i]] = kv[i+1]
		}
		return env
	}

	cfg, err := parse(lookup(with(EnvGitSvcAddr, "git-svc:9090")))
	if err != nil || cfg.GitSvcAddr != "git-svc:9090" {
		t.Errorf("git-svc address: %+v %v", cfg, err)
	}
	if cfg, _ := parse(lookup(with())); cfg.GitSvcAddr != "" {
		t.Errorf("unset address became %q", cfg.GitSvcAddr)
	}
	if _, err := parse(lookup(with(EnvGitSvcAddr, "git-svc"))); err == nil || !strings.Contains(err.Error(), EnvGitSvcAddr) {
		t.Errorf("address without a port: %v", err)
	}
	_, err = parse(lookup(with(EnvGitSvcAddr, "git-svc:9090", EnvDev, "true", EnvDevConfigDir, t.TempDir())))
	if err == nil || !strings.Contains(err.Error(), EnvGitSvcAddr) || !strings.Contains(err.Error(), EnvDevConfigDir) {
		t.Errorf("both sources set: %v", err)
	}
}

func TestParseSourceMax(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	base := map[string]string{EnvPostgresDSN: "postgres://x", EnvSecretsKey: base64.StdEncoding.EncodeToString(key)}
	with := func(v string) map[string]string {
		m := map[string]string{EnvSourceMaxMB: v}
		for k, val := range base {
			m[k] = val
		}
		return m
	}

	cfg, err := parse(lookup(base))
	if err != nil || cfg.SourceMaxBytes != 256<<20 {
		t.Errorf("default: %d bytes, %v; want 256 MiB", cfg.SourceMaxBytes, err)
	}
	cfg, err = parse(lookup(with("1024")))
	if err != nil || cfg.SourceMaxBytes != 1<<30 {
		t.Errorf("1024: %d bytes, %v; want 1 GiB", cfg.SourceMaxBytes, err)
	}
	for _, bad := range []string{"0", "-5", "10241", "1.5", "lots"} {
		if _, err := parse(lookup(with(bad))); err == nil || !strings.Contains(err.Error(), EnvSourceMaxMB) {
			t.Errorf("%q: err = %v, want one naming %s", bad, err, EnvSourceMaxMB)
		}
	}
}

func TestParseArtifactSettings(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	env := func(kv ...string) map[string]string {
		m := map[string]string{EnvPostgresDSN: "postgres://x", EnvSecretsKey: base64.StdEncoding.EncodeToString(key)}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}

	cfg, err := parse(lookup(env()))
	if err != nil || cfg.BucketURL != "" || cfg.ArtifactMaxBytes != 10<<20 {
		t.Errorf("default: bucket %q, %d bytes, %v; want no bucket and 10 MiB", cfg.BucketURL, cfg.ArtifactMaxBytes, err)
	}
	for _, ok := range []string{"file:///var/lib/git2/bucket", "s3://git2?region=eu-central-1&endpoint=https://s3.example.com&use_path_style=true"} {
		if cfg, err := parse(lookup(env(EnvBucketURL, ok))); err != nil || cfg.BucketURL != ok {
			t.Errorf("%q: %q, %v", ok, cfg.BucketURL, err)
		}
	}
	for _, bad := range []string{"/var/lib/git2/bucket", "gs://git2", "http://internal-minio:9000/git2"} {
		_, err := parse(lookup(env(EnvBucketURL, bad)))
		if err == nil || !strings.Contains(err.Error(), EnvBucketURL) {
			t.Errorf("%q: err = %v, want one naming %s", bad, err, EnvBucketURL)
		}
		if err != nil && strings.Contains(err.Error(), bad) {
			t.Errorf("%q: the error quotes the URL, which may name internal hosts: %v", bad, err)
		}
	}
	if cfg, err := parse(lookup(env(EnvArtifactMaxMB, "512"))); err != nil || cfg.ArtifactMaxBytes != 512<<20 {
		t.Errorf("512: %d bytes, %v", cfg.ArtifactMaxBytes, err)
	}
	for _, bad := range []string{"0", "10241", "big"} {
		if _, err := parse(lookup(env(EnvArtifactMaxMB, bad))); err == nil || !strings.Contains(err.Error(), EnvArtifactMaxMB) {
			t.Errorf("%q: err = %v, want one naming %s", bad, err, EnvArtifactMaxMB)
		}
	}
}

func TestParseEventSinks(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	env := func(v string) map[string]string {
		return map[string]string{EnvPostgresDSN: "postgres://x", EnvSecretsKey: base64.StdEncoding.EncodeToString(key), EnvEventSinks: v}
	}

	cfg, err := parse(lookup(env(" dash-api:9090 = ci.v1.PipelineFinished | ci.v1.JobFinished , admin-api:9090=ci.v1.PipelineCreated ,")))
	if err != nil {
		t.Fatal(err)
	}
	want := []EventSink{
		{Addr: "dash-api:9090", Types: []string{"ci.v1.PipelineFinished", "ci.v1.JobFinished"}},
		{Addr: "admin-api:9090", Types: []string{"ci.v1.PipelineCreated"}},
	}
	if len(cfg.EventSinks) != len(want) {
		t.Fatalf("sinks %+v, want %+v", cfg.EventSinks, want)
	}
	for i := range want {
		if cfg.EventSinks[i].Addr != want[i].Addr || strings.Join(cfg.EventSinks[i].Types, "|") != strings.Join(want[i].Types, "|") {
			t.Errorf("sink %d = %+v, want %+v", i, cfg.EventSinks[i], want[i])
		}
	}

	if cfg, err := parse(lookup(env("  "))); err != nil || len(cfg.EventSinks) != 0 {
		t.Errorf("blank: %+v, %v; want no sinks", cfg.EventSinks, err)
	}

	for bad, says := range map[string]string{
		"dash-api:9090":                                     "want host:port=type|type",
		"dash-api=ci.v1.PipelineFinished":                   "missing port",
		"dash-api:9090=git.v1.RepositoryPushed":             `unknown event type "git.v1.RepositoryPushed"`,
		"dash-api:9090=":                                    "empty event type",
		"dash-api:9090=ci.v1.JobFinished|ci.v1.JobFinished": "ci.v1.JobFinished is listed twice",
		"a:1=ci.v1.JobFinished,a:1=ci.v1.PipelineCreated":   "a:1 is listed twice",
	} {
		_, err := parse(lookup(env(bad)))
		if err == nil || !strings.Contains(err.Error(), EnvEventSinks) || !strings.Contains(err.Error(), says) {
			t.Errorf("%q: err = %v, want one naming %s and saying %q", bad, err, EnvEventSinks, says)
		}
	}
}

func TestParseMetricsAddr(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	env := func(kv ...string) map[string]string {
		m := map[string]string{EnvPostgresDSN: "postgres://x", EnvSecretsKey: base64.StdEncoding.EncodeToString(key)}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	for _, tc := range []struct {
		value, want string
		ok          bool
	}{
		{"", DefaultMetricsAddr, true},
		{"off", "", true},
		{"127.0.0.1:9192", "127.0.0.1:9192", true},
		{":9300", ":9300", true},
		{"9092", "", false},
		{"no", "", false},
	} {
		vars := env()
		if tc.value != "" {
			vars = env(EnvMetricsAddr, tc.value)
		}
		cfg, err := parse(lookup(vars))
		switch {
		case !tc.ok && (err == nil || !strings.Contains(err.Error(), EnvMetricsAddr)):
			t.Errorf("%q: err = %v, want one naming %s", tc.value, err, EnvMetricsAddr)
		case tc.ok && (err != nil || cfg.MetricsAddr != tc.want):
			t.Errorf("%q: addr %q, err %v; want %q", tc.value, cfg.MetricsAddr, err, tc.want)
		}
	}
}
