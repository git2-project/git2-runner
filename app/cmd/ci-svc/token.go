package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	civ1 "github.com/git2-project/git2-runner/app/gen/go/ci/v1"
	"github.com/git2-project/git2-runner/app/internal/cisvc/config"
)

// tokenTimeout bounds the call; ci-svc answers in milliseconds.
const tokenTimeout = 10 * time.Second

// tokenCommand is `ci-svc registration-token`: it asks the ci-svc running
// on this host (by default 127.0.0.1 at the port of GIT2_CISVC_GRPC_ADDR)
// for a one-time runner registration token, and prints only the token on
// stdout, so it can be piped. It is for operators until the console has a
// runners screen: run it inside the ci-svc container, for example
//
//	docker compose exec ci-svc /usr/local/bin/ci-svc registration-token -description build-01
//
// Whoever can run a command in that container can already read the
// database and the secrets key, so it adds no access.
func tokenCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ci-svc registration-token", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "", "ci-svc internal address (default 127.0.0.1 at the port of "+config.EnvGRPCAddr+", else 9090)")
	desc := fs.String("description", "", "note for admins, for example the build host's name (at most 200 characters)")
	expires := fs.Duration("expires-in", time.Hour, "how long the token stays valid if unused (1m to 168h)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "ci-svc registration-token: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if *addr == "" {
		*addr = localAddr(os.Getenv(config.EnvGRPCAddr))
	}
	ctx, cancel := context.WithTimeout(context.Background(), tokenTimeout)
	defer cancel()
	resp, err := createToken(ctx, *addr, *desc, *expires)
	if err != nil {
		fmt.Fprintf(stderr, "ci-svc registration-token: %s: %s\n", *addr, status.Convert(err).Message())
		return 1
	}
	fmt.Fprintln(stdout, resp.GetToken())
	fmt.Fprintf(stderr, "valid until %s; use it once: git2-runner register -url https://<instance>:9091 -token <token>\n",
		resp.GetExpiresAt().AsTime().UTC().Format(time.RFC3339))
	return 0
}

func createToken(ctx context.Context, addr, desc string, expires time.Duration) (*civ1.CreateRegistrationTokenResponse, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	return civ1.NewRunnerAdminServiceClient(conn).CreateRegistrationToken(ctx, &civ1.CreateRegistrationTokenRequest{
		Description: desc,
		ExpiresIn:   durationpb.New(expires),
	})
}
