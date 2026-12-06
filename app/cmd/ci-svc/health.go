package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/git2-project/git2-runner/app/internal/cisvc/config"
)

// healthTimeout bounds one health check, well inside a container
// runtime's usual 5-second check timeout.
const healthTimeout = 3 * time.Second

// healthCommand is `ci-svc health`: exit 0 when the standard gRPC health
// service answers SERVING, 1 otherwise, also for a bad flag. By default it asks 127.0.0.1 at
// the port of GIT2_CISVC_GRPC_ADDR (:9090), so it checks the ci-svc in the
// same container, and reads no other setting: a check must not fail on a
// variable only serve needs.
func healthCommand(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("ci-svc health", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "", "host:port to check (default 127.0.0.1 at the port of "+config.EnvGRPCAddr+", else 9090)")
	if err := fs.Parse(args); err != nil {
		// 1, not the usual 2: Docker reserves exit code 2 in health checks.
		return 1
	}
	if *addr == "" {
		*addr = localAddr(os.Getenv(config.EnvGRPCAddr))
	}
	ctx, cancel := context.WithTimeout(context.Background(), healthTimeout)
	defer cancel()
	if err := checkHealth(ctx, *addr); err != nil {
		fmt.Fprintf(stderr, "ci-svc health: %s: %v\n", *addr, err)
		return 1
	}
	return 0
}

// localAddr is 127.0.0.1 at the port of a listen address such as ":9090"
// or "0.0.0.0:9090"; ci-svc's default port when it has none.
func localAddr(listen string) string {
	port := "9090"
	if _, p, err := net.SplitHostPort(listen); err == nil && p != "" {
		port = p
	}
	return net.JoinHostPort("127.0.0.1", port)
}

// checkHealth asks the gRPC health service at addr about the whole server
// (the empty service name).
func checkHealth(ctx context.Context, addr string) error {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	resp, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		return err
	}
	if s := resp.GetStatus(); s != healthpb.HealthCheckResponse_SERVING {
		return fmt.Errorf("status %s", s)
	}
	return nil
}
