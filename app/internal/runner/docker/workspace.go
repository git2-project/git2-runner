package docker

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/moby/moby/client"
)

// badEntryError means the commit has an entry the runner will not put in
// the workspace. Its message is for the job log.
type badEntryError struct {
	name, why string
}

func (e *badEntryError) Error() string { return fmt.Sprintf("the entry %q %s", e.name, e.why) }

// copySource puts the job's commit into its workspace volume through the
// container, before the container starts. Docker extracts it as the
// container's user (CopyUIDGID), so an image that runs as a non-root user
// can write in /workspace. The workspace directory itself is an entry of
// the archive, at the container's root: copied into /workspace, the
// volume's root would stay owned by root.
func (e *Executor) copySource(ctx context.Context, containerID string, src io.Reader) error {
	pr, pw := io.Pipe()
	rewritten := make(chan error, 1)
	go func() {
		err := prefixArchive(pw, src, strings.TrimPrefix(workdir, "/"))
		_ = pw.CloseWithError(err)
		rewritten <- err
	}()
	_, err := e.cli.CopyToContainer(ctx, containerID, client.CopyToContainerOptions{
		DestinationPath: "/",
		Content:         pr,
		CopyUIDGID:      true,
	})
	_ = pr.Close() // stops the rewrite if Docker stopped reading
	if rerr := <-rewritten; rerr != nil && !errors.Is(rerr, io.ErrClosedPipe) {
		return rerr
	}
	return err
}

// prefixArchive copies the tar archive r to w with every entry moved
// under dir, which comes first as an entry of its own. It refuses what a
// Git checkout would not write: an entry that leaves the repository (a
// ".." component or an absolute name), one below a symbolic link of the
// archive, and anything but files, directories and symbolic links.
// Symbolic links may point anywhere: Docker resolves them inside the
// container, never on the host.
func prefixArchive(w io.Writer, r io.Reader, dir string) error {
	tr := tar.NewReader(r)
	tw := tar.NewWriter(w)
	if err := tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeDir, Name: dir + "/", Mode: 0o755, ModTime: time.Unix(0, 0),
	}); err != nil {
		return err
	}
	symlinks := map[string]bool{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read the commit's archive: %w", err)
		}
		switch h.Typeflag {
		case tar.TypeXGlobalHeader:
			continue // git archive's comment naming the commit
		case tar.TypeReg, tar.TypeDir, tar.TypeSymlink:
		default:
			return &badEntryError{h.Name, "is not a file, a directory or a symbolic link"}
		}
		name, ok := cleanName(h.Name)
		switch {
		case !ok:
			return &badEntryError{h.Name, "leaves the repository"}
		case name == "":
			continue // the archive's root: dir stands for it
		}
		for p := path.Dir(name); p != "."; p = path.Dir(p) {
			if symlinks[p] {
				return &badEntryError{h.Name, "is below a symbolic link"}
			}
		}
		if h.Typeflag == tar.TypeSymlink {
			symlinks[name] = true
		}
		out := &tar.Header{
			Typeflag: h.Typeflag,
			Name:     dir + "/" + name,
			Linkname: h.Linkname,
			Mode:     h.Mode & 0o777, // no setuid, setgid or sticky bits
			Size:     h.Size,
			ModTime:  h.ModTime,
		}
		if h.Typeflag == tar.TypeDir {
			out.Name += "/"
		}
		if err := tw.WriteHeader(out); err != nil {
			return err
		}
		if h.Typeflag == tar.TypeReg {
			// Not a decompression: an entry is no larger than the archive,
			// and ci-svc caps that (GIT2_CISVC_SOURCE_MAX_MB).
			if _, err := io.Copy(tw, tr); err != nil { //nolint:gosec // see above
				return fmt.Errorf("read the commit's archive: %w", err)
			}
		}
	}
	return tw.Close()
}

// cleanName returns an archive entry's name relative to the repository
// root, "" for the root itself, and false when it leaves the repository.
func cleanName(name string) (string, bool) {
	name = strings.TrimSuffix(name, "/")
	if strings.HasPrefix(name, "/") {
		return "", false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", false
		}
	}
	clean := path.Clean(name)
	if clean == "." {
		return "", true
	}
	return clean, true
}

// collect hands a tar of the job's working directory to fn.
func (e *Executor) collect(ctx context.Context, containerID string, fn func(io.Reader) error) error {
	res, err := e.cli.CopyFromContainer(ctx, containerID, client.CopyFromContainerOptions{SourcePath: workdir})
	if err != nil {
		return fmt.Errorf("copy the workspace out: %w", err)
	}
	defer func() { _ = res.Content.Close() }()
	return fn(res.Content)
}
