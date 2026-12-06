package main

import (
	"bytes"
	"net"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// healthServer serves the standard health service on a free local port
// with the given status, and returns its address.
func healthServer(t *testing.T, status healthpb.HealthCheckResponse_ServingStatus) string {
	t.Helper()
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	h := health.NewServer()
	h.SetServingStatus("", status)
	healthpb.RegisterHealthServer(srv, h)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func TestHealthCommand(t *testing.T) {
	t.Parallel()
	closed := func() string { // a port nobody listens on
		lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := lis.Addr().String()
		_ = lis.Close()
		return addr
	}
	for _, tc := range []struct {
		name string
		addr string
		want int
	}{
		{"serving", healthServer(t, healthpb.HealthCheckResponse_SERVING), 0},
		{"not serving", healthServer(t, healthpb.HealthCheckResponse_NOT_SERVING), 1},
		{"nothing listens", closed(), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stderr bytes.Buffer
			if got := healthCommand([]string{"-addr", tc.addr}, &stderr); got != tc.want {
				t.Errorf("exit %d, want %d (stderr %q)", got, tc.want, stderr.String())
			}
			if tc.want != 0 && !strings.Contains(stderr.String(), tc.addr) {
				t.Errorf("stderr %q does not name the address", stderr.String())
			}
		})
	}
}

func TestHealthChecksTheLocalServicePort(t *testing.T) {
	t.Parallel()
	for listen, want := range map[string]string{
		"":             "127.0.0.1:9090",
		":9090":        "127.0.0.1:9090",
		":7000":        "127.0.0.1:7000",
		"0.0.0.0:7001": "127.0.0.1:7001",
		"[::]:7002":    "127.0.0.1:7002",
		"nonsense":     "127.0.0.1:9090",
	} {
		if got := localAddr(listen); got != want {
			t.Errorf("localAddr(%q) = %q, want %q", listen, got, want)
		}
	}
}

// Docker reserves exit code 2 in health checks, so a bad flag is 1 too.
func TestHealthBadFlagExitsOne(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	if got := healthCommand([]string{"-nope"}, &stderr); got != 1 {
		t.Errorf("exit %d, want 1", got)
	}
}
