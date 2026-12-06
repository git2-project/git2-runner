package main

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	civ1 "github.com/git2-project/git2-runner/app/gen/go/ci/v1"
)

// fakeAdmin answers CreateRegistrationToken and remembers the request.
type fakeAdmin struct {
	civ1.UnimplementedRunnerAdminServiceServer
	got *civ1.CreateRegistrationTokenRequest
	err error
}

func (f *fakeAdmin) CreateRegistrationToken(_ context.Context, req *civ1.CreateRegistrationTokenRequest) (*civ1.CreateRegistrationTokenResponse, error) {
	f.got = req
	if f.err != nil {
		return nil, f.err
	}
	return &civ1.CreateRegistrationTokenResponse{Token: "g2rt_test", ExpiresAt: timestamppb.New(time.Date(2026, 12, 5, 13, 0, 0, 0, time.UTC))}, nil
}

func adminServer(t *testing.T, f *fakeAdmin) string {
	t.Helper()
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	civ1.RegisterRunnerAdminServiceServer(srv, f)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func TestRegistrationTokenPrintsOnlyTheToken(t *testing.T) {
	t.Parallel()
	f := &fakeAdmin{}
	addr := adminServer(t, f)
	var stdout, stderr bytes.Buffer
	code := tokenCommand([]string{"-addr", addr, "-description", "build-01", "-expires-in", "2h"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	if stdout.String() != "g2rt_test\n" {
		t.Errorf("stdout %q, want only the token and a newline", stdout.String())
	}
	if !strings.Contains(stderr.String(), "2026-12-05T13:00:00Z") {
		t.Errorf("stderr %q does not say when the token expires", stderr.String())
	}
	if f.got.GetDescription() != "build-01" || f.got.GetExpiresIn().AsDuration() != 2*time.Hour {
		t.Errorf("sent %v, want description build-01 and 2h", f.got)
	}
}

func TestRegistrationTokenFailures(t *testing.T) {
	t.Parallel()
	refused := adminServer(t, &fakeAdmin{err: status.Error(codes.InvalidArgument, "expires_in: at most 7 days")})
	for _, tc := range []struct {
		name string
		args []string
		code int
		msg  string
	}{
		{"ci-svc refuses", []string{"-addr", refused, "-expires-in", "999h"}, 1, "expires_in: at most 7 days"},
		{"stray argument", []string{"build-01"}, 2, "unexpected argument"},
		{"bad flag", []string{"-expires-in", "soon"}, 2, "invalid value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			if code := tokenCommand(tc.args, &stdout, &stderr); code != tc.code {
				t.Errorf("exit %d, want %d", code, tc.code)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout %q, want nothing", stdout.String())
			}
			if !strings.Contains(stderr.String(), tc.msg) {
				t.Errorf("stderr %q does not contain %q", stderr.String(), tc.msg)
			}
		})
	}
}
