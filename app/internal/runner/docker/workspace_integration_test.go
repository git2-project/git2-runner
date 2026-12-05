//go:build integration

package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	civ1 "github.com/git2-project/git2-runner/app/gen/go/ci/v1"
	"github.com/git2-project/git2-runner/app/internal/runner"
)

// nonRootImage makes an image from alpine that runs as nobody (65534), as
// many images do, and removes it after the test.
func nonRootImage(t *testing.T, e *Executor) string {
	t.Helper()
	ctx := t.Context()
	if err := e.ensureImage(ctx, image, io.Discard); err != nil {
		t.Fatalf("pull %s: %v", image, err)
	}
	c, err := e.cli.ContainerCreate(ctx, client.ContainerCreateOptions{Config: &container.Config{Image: image}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = e.cli.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true}) }()
	ref := "git2-runner-test/nonroot:" + uuid.NewString()[:8]
	if _, err := e.cli.ContainerCommit(ctx, c.ID, client.ContainerCommitOptions{Reference: ref, Changes: []string{"USER nobody"}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Not t.Context(): it is canceled before cleanups run.
		_, _ = e.cli.ImageRemove(context.Background(), ref, client.ImageRemoveOptions{Force: true})
	})
	return ref
}

// gitArchive is a commit as git archive writes it.
func gitArchive(t *testing.T) []byte {
	t.Helper()
	return makeTar(t,
		entry{name: "hello.txt", body: "hello from the commit\n", typ: tar.TypeReg},
		entry{name: "tools/", typ: tar.TypeDir, mode: 0o755},
		entry{name: "tools/build.sh", body: "#!/bin/sh\necho built\n", typ: tar.TypeReg, mode: 0o755},
		entry{name: "greeting", link: "hello.txt", typ: tar.TypeSymlink, mode: 0o777},
	)
}

func TestRunWithSource(t *testing.T) {
	e := newExecutor(t)
	for _, tc := range []struct {
		name, image, uid string
	}{
		{"root image", image, "0"},
		{"non-root image", nonRootImage(t, e), "65534"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out buffer
			res := e.Run(t.Context(), runner.Spec{
				JobID: uuid.NewString(),
				Image: tc.image,
				Script: runner.BuildScript([]string{
					`echo "uid=$(id -u)"`,
					`cat hello.txt`,
					`./tools/build.sh`,
					`echo "link=$(readlink greeting)"`,
					`echo "owner=$(stat -c %u hello.txt) $(stat -c %u .)"`,
					`touch at-root && echo root-writable`,
					`touch tools/new && echo dir-writable`,
					`test ! -e .git && echo no-git`,
				}),
				Source: bytes.NewReader(gitArchive(t)),
			}, &out)
			log := out.String()
			if res.ExitCode != 0 || res.Failure != civ1.JobFailureReason_JOB_FAILURE_REASON_UNSPECIFIED {
				t.Fatalf("result = %+v\n%s", res, log)
			}
			for _, want := range []string{
				"uid=" + tc.uid, "hello from the commit", "built", "link=hello.txt",
				"owner=" + tc.uid + " " + tc.uid, "root-writable", "dir-writable", "no-git",
			} {
				if !strings.Contains(log, want) {
					t.Errorf("log lacks %q:\n%s", want, log)
				}
			}
		})
	}
}

func TestRunRefusesBadSource(t *testing.T) {
	e := newExecutor(t)
	var out buffer
	res := e.Run(t.Context(), runner.Spec{
		JobID:  uuid.NewString(),
		Image:  image,
		Script: runner.BuildScript([]string{"echo the script ran"}),
		Source: bytes.NewReader(makeTar(t,
			entry{name: "ok.txt", body: "fine", typ: tar.TypeReg},
			entry{name: "sub/..", typ: tar.TypeDir, mode: 0o755},
		)),
	}, &out)
	log := out.String()
	if res.Failure != civ1.JobFailureReason_JOB_FAILURE_REASON_RUNNER_SYSTEM_FAILURE {
		t.Fatalf("result = %+v, want a failed job\n%s", res, log)
	}
	if want := `the commit's files cannot be put in /workspace: the entry "sub/.." leaves the repository`; !strings.Contains(log, want) {
		t.Errorf("log lacks %q:\n%s", want, log)
	}
	if strings.Contains(log, "the script ran") {
		t.Errorf("the script ran with a refused workspace:\n%s", log)
	}
}

// Collect gets the working directory as Docker copies it out, with files
// the script wrote under "workspace/", and only after the script exited 0.
func TestRunCollectsTheWorkspace(t *testing.T) {
	e := newExecutor(t)
	for _, tc := range []struct {
		name    string
		script  []string
		collect bool
	}{
		{"script succeeded", []string{"mkdir -p bin", "echo built > bin/app"}, true},
		{"script failed", []string{"mkdir -p bin", "echo built > bin/app", "false"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var names []string
			body := ""
			collected := false
			var out buffer
			res := e.Run(t.Context(), runner.Spec{
				JobID:  uuid.NewString(),
				Image:  image,
				Script: runner.BuildScript(tc.script),
				Collect: func(r io.Reader) error {
					collected = true
					tr := tar.NewReader(r)
					for {
						h, err := tr.Next()
						if err == io.EOF {
							return nil
						}
						if err != nil {
							return err
						}
						names = append(names, h.Name)
						if h.Name == "workspace/bin/app" {
							b, _ := io.ReadAll(tr)
							body = string(b)
						}
					}
				},
			}, &out)
			if collected != tc.collect {
				t.Fatalf("Collect called = %v, want %v (result %+v)\n%s", collected, tc.collect, res, out.String())
			}
			if !tc.collect {
				return
			}
			if res.ExitCode != 0 || res.Failure != civ1.JobFailureReason_JOB_FAILURE_REASON_UNSPECIFIED {
				t.Fatalf("result = %+v\n%s", res, out.String())
			}
			if body != "built\n" {
				t.Errorf("workspace/bin/app = %q, want %q; entries %q", body, "built\n", names)
			}
		})
	}
}
