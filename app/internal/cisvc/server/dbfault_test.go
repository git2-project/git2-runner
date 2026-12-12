package server

import (
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"

	civ1 "github.com/git2-project/git2-runner/app/gen/go/ci/v1"
	"github.com/git2-project/git2-runner/app/internal/cisvc/runners"
)

// deadPool returns a pool whose every query fails to connect: nothing
// listens on its address.
func deadPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	_ = lis.Close()
	pool, err := pgxpool.New(t.Context(), "postgres://git2:git2@"+addr+"/git2?connect_timeout=2&sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// TestDatabaseFaultIsNeverUnauthenticated: while PostgreSQL cannot be
// reached, a runner's token cannot be checked. ci-svc answers UNAVAILABLE,
// so the runner keeps its token and retries, and an admin call answers the
// same. A missing token is still UNAUTHENTICATED, decided before the
// database (NFR-22, TC-CI-21).
func TestDatabaseFaultIsNeverUnauthenticated(t *testing.T) {
	d := Deps{
		Runners: runners.NewService(deadPool(t)),
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	rs := civ1.NewRunnerServiceClient(serve(t, NewRunner(d, nil)))
	admin := civ1.NewRunnerAdminServiceClient(serve(t, NewInternal(d, false)))
	ctx := t.Context()
	authed := metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer g2r_"+strings.Repeat("A", 43))

	_, err := rs.RequestJob(authed, &civ1.RequestJobRequest{})
	wantCode(t, "RequestJob (unary, token checked in the database)", err, codes.Unavailable)

	stream, err := rs.GetJobSource(authed, &civ1.GetJobSourceRequest{JobId: uuid.NewString()})
	if err == nil {
		_, err = stream.Recv()
	}
	wantCode(t, "GetJobSource (stream, token checked in the database)", err, codes.Unavailable)

	_, err = admin.ListRunners(ctx, &civ1.ListRunnersRequest{})
	wantCode(t, "ListRunners (admin)", err, codes.Unavailable)

	_, err = rs.RequestJob(ctx, &civ1.RequestJobRequest{})
	wantCode(t, "RequestJob without a token", err, codes.Unauthenticated)
	notRunner := metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer not-a-runner-token")
	_, err = rs.RequestJob(notRunner, &civ1.RequestJobRequest{})
	wantCode(t, "RequestJob with a malformed token", err, codes.Unauthenticated)
}
