// Package server wires ci-svc's gRPC services, interceptors and the
// mapping from domain errors to gRPC status codes.
//
// ci-svc serves two ports (plan §3.1):
//   - the internal port, with PipelineService, RunnerAdminService,
//     SecretService and events.v1.EventSink (ADR 0010), reachable only
//     inside the instance network;
//   - the runner port, with RunnerService only, reachable from build hosts.
//     Every call except RegisterRunner needs a runner token.
//
// Both ports also serve the standard gRPC health service. On the internal
// port it also reports each dependency under its own name ("postgres",
// "redis", "bucket"; see SetDependency).
package server

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	eventsv1 "github.com/git2-project/git2-codeplane/gen/go/events/v1"

	civ1 "github.com/git2-project/git2-runner/app/gen/go/ci/v1"
	"github.com/git2-project/git2-runner/app/internal/cisvc/artifacts"
	"github.com/git2-project/git2-runner/app/internal/cisvc/inbox"
	"github.com/git2-project/git2-runner/app/internal/cisvc/metrics"
	"github.com/git2-project/git2-runner/app/internal/cisvc/pipeline"
	"github.com/git2-project/git2-runner/app/internal/cisvc/ratelimit"
	"github.com/git2-project/git2-runner/app/internal/cisvc/runners"
	"github.com/git2-project/git2-runner/app/internal/cisvc/secrets"
	"github.com/git2-project/git2-runner/app/internal/cisvc/source"
)

// Deps are the domain services behind the gRPC API.
type Deps struct {
	Pipelines *pipeline.Service
	Runners   *runners.Service
	Secrets   *secrets.Service
	// Inbox stores the events other services deliver to EventSink.
	Inbox *inbox.Service
	// RegisterLimit limits RegisterRunner attempts per client address. May
	// be nil.
	RegisterLimit *ratelimit.Limiter
	// Source streams a job's commit to its runner (GetJobSource). Nil
	// answers UNAVAILABLE.
	Source source.Archiver
	// SourceMax caps one job's archive, in bytes.
	SourceMax int64
	// Artifacts stores and serves job artifacts. Required; without a
	// bucket it refuses to store any.
	Artifacts *artifacts.Service
	// Metrics counts and times every request. May be nil.
	Metrics *metrics.Metrics
	Log     *slog.Logger
}

// interceptors puts the metrics first, so they see every request's final
// code, a refused runner token or a recovered panic included.
func (d Deps) interceptors(unary []grpc.UnaryServerInterceptor, stream []grpc.StreamServerInterceptor) []grpc.ServerOption {
	if d.Metrics != nil {
		unary = append([]grpc.UnaryServerInterceptor{d.Metrics.UnaryInterceptor()}, unary...)
		stream = append([]grpc.StreamServerInterceptor{d.Metrics.StreamInterceptor()}, stream...)
	}
	return []grpc.ServerOption{grpc.ChainUnaryInterceptor(unary...), grpc.ChainStreamInterceptor(stream...)}
}

// Server is one gRPC server with its health service.
type Server struct {
	grpc     *grpc.Server
	health   *health.Server
	services []string
}

// NewInternal builds the internal server. reflection registers the gRPC
// reflection service, for grpcurl; dev only.
func NewInternal(d Deps, reflect bool) *Server {
	gs := grpc.NewServer(d.interceptors(
		[]grpc.UnaryServerInterceptor{logUnary(d.Log), recoverUnary(d.Log)},
		[]grpc.StreamServerInterceptor{logStream(d.Log), recoverStream(d.Log)})...)
	civ1.RegisterPipelineServiceServer(gs, &pipelineServer{d: d})
	civ1.RegisterRunnerAdminServiceServer(gs, &adminServer{d: d})
	civ1.RegisterSecretServiceServer(gs, &secretServer{d: d})
	eventsv1.RegisterEventSinkServer(gs, &eventSinkServer{d: d})
	if reflect {
		reflection.Register(gs)
	}
	return newServer(gs,
		civ1.PipelineService_ServiceDesc.ServiceName,
		civ1.RunnerAdminService_ServiceDesc.ServiceName,
		civ1.SecretService_ServiceDesc.ServiceName,
		eventsv1.EventSink_ServiceDesc.ServiceName)
}

// NewRunner builds the runner server. With tlsConfig nil it serves
// plaintext, for development or behind a proxy that terminates TLS.
func NewRunner(d Deps, tlsConfig *tls.Config) *Server {
	opts := d.interceptors(
		[]grpc.UnaryServerInterceptor{logUnary(d.Log), recoverUnary(d.Log), authRunner(d.Runners, d.Log)},
		[]grpc.StreamServerInterceptor{logStream(d.Log), recoverStream(d.Log), authRunnerStream(d.Runners, d.Log)})
	if tlsConfig != nil {
		opts = append(opts, grpc.Creds(credentials.NewTLS(tlsConfig)))
	}
	gs := grpc.NewServer(opts...)
	civ1.RegisterRunnerServiceServer(gs, &runnerServer{d: d})
	return newServer(gs, civ1.RunnerService_ServiceDesc.ServiceName)
}

func newServer(gs *grpc.Server, services ...string) *Server {
	hs := health.NewServer()
	services = append([]string{""}, services...)
	for _, name := range services {
		hs.SetServingStatus(name, healthpb.HealthCheckResponse_NOT_SERVING)
	}
	healthpb.RegisterHealthServer(gs, hs)
	return &Server{grpc: gs, health: hs, services: services}
}

// Serve marks the server healthy and serves on lis until Shutdown.
func (s *Server) Serve(lis net.Listener) error {
	for _, name := range s.services {
		s.health.SetServingStatus(name, healthpb.HealthCheckResponse_SERVING)
	}
	return s.grpc.Serve(lis)
}

// SetDependency reports a dependency's latest check under its own name in
// the gRPC health service: SERVING when it answered, NOT_SERVING when it
// did not. The server's own status ("") does not depend on it: ci-svc
// keeps serving while a dependency is down. After Shutdown it changes
// nothing.
func (s *Server) SetDependency(name string, up bool) {
	st := healthpb.HealthCheckResponse_NOT_SERVING
	if up {
		st = healthpb.HealthCheckResponse_SERVING
	}
	s.health.SetServingStatus(name, st)
}

// Shutdown marks the server unhealthy, then waits for in-flight RPCs to
// finish. If ctx ends first, the remaining RPCs are canceled. Long polls
// and log streams end at once: their contexts are canceled by Stop.
func (s *Server) Shutdown(ctx context.Context) {
	s.health.Shutdown()
	done := make(chan struct{})
	go func() {
		s.grpc.GracefulStop()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		s.grpc.Stop()
		<-done
	}
}
