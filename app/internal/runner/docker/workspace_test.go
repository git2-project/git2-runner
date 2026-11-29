package docker

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

// entry is one tar entry for a test archive.
type entry struct {
	name, link, body string
	typ              byte
	mode             int64
}

// makeTar builds an archive like git archive's: a global header naming
// the commit, then the entries.
func makeTar(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header",
		PAXRecords: map[string]string{"comment": "9fceb02d0ae598e95dc970b74767f19372d61af8"},
	}); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		h := &tar.Header{Typeflag: e.typ, Name: e.name, Linkname: e.link, Mode: mode, Size: int64(len(e.body))}
		if e.typ != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			if _, err := io.WriteString(tw, e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPrefixArchive(t *testing.T) {
	in := makeTar(t,
		entry{name: "README.md", body: "hello\n", typ: tar.TypeReg},
		entry{name: "bin/", typ: tar.TypeDir, mode: 0o755},
		entry{name: "bin/build.sh", body: "#!/bin/sh\n", typ: tar.TypeReg, mode: 0o4755},
		entry{name: "docs", link: "README.md", typ: tar.TypeSymlink, mode: 0o777},
		entry{name: "passwd", link: "/etc/passwd", typ: tar.TypeSymlink, mode: 0o777},
		entry{name: "./", typ: tar.TypeDir, mode: 0o755},
	)
	var out bytes.Buffer
	if err := prefixArchive(&out, bytes.NewReader(in), "workspace"); err != nil {
		t.Fatal(err)
	}

	type got struct {
		name, link, body string
		typ              byte
		mode             int64
	}
	want := []got{
		{name: "workspace/", typ: tar.TypeDir, mode: 0o755},
		{name: "workspace/README.md", body: "hello\n", typ: tar.TypeReg, mode: 0o644},
		{name: "workspace/bin/", typ: tar.TypeDir, mode: 0o755},
		{name: "workspace/bin/build.sh", body: "#!/bin/sh\n", typ: tar.TypeReg, mode: 0o755}, // setuid dropped
		{name: "workspace/docs", link: "README.md", typ: tar.TypeSymlink, mode: 0o777},
		{name: "workspace/passwd", link: "/etc/passwd", typ: tar.TypeSymlink, mode: 0o777},
	}
	tr := tar.NewReader(&out)
	for i := 0; ; i++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			if i != len(want) {
				t.Errorf("%d entries, want %d", i, len(want))
			}
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		g := got{name: h.Name, link: h.Linkname, body: string(body), typ: h.Typeflag, mode: h.Mode}
		if i >= len(want) {
			t.Errorf("extra entry %+v", g)
			continue
		}
		if g != want[i] {
			t.Errorf("entry %d = %+v, want %+v", i, g, want[i])
		}
	}
}

func TestPrefixArchiveRefuses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries []entry
		bad     string
	}{
		// git-svc accepts such trees (no fsck): git archive writes "sub/..".
		{"dot-dot entry", []entry{{name: "sub/..", typ: tar.TypeDir}}, `"sub/.." leaves the repository`},
		{"dot-dot file", []entry{{name: "../escape", body: "x", typ: tar.TypeReg}}, `"../escape" leaves the repository`},
		{"dot-dot in the middle", []entry{{name: "a/../../b", body: "x", typ: tar.TypeReg}}, "leaves the repository"},
		{"absolute", []entry{{name: "/etc/passwd", body: "x", typ: tar.TypeReg}}, "leaves the repository"},
		{"below a symlink", []entry{
			{name: "etc", link: "/etc", typ: tar.TypeSymlink},
			{name: "etc/passwd", body: "x", typ: tar.TypeReg},
		}, `"etc/passwd" is below a symbolic link`},
		{"below a nested symlink", []entry{
			{name: "a/", typ: tar.TypeDir},
			{name: "a/b", link: "/", typ: tar.TypeSymlink},
			{name: "a/b/c/d", body: "x", typ: tar.TypeReg},
		}, "is below a symbolic link"},
		{"hard link", []entry{{name: "h", link: "README.md", typ: tar.TypeLink}}, `"h" is not a file, a directory or a symbolic link`},
		{"device", []entry{{name: "dev", typ: tar.TypeChar}}, "is not a file, a directory or a symbolic link"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := prefixArchive(io.Discard, bytes.NewReader(makeTar(t, tc.entries...)), "workspace")
			var bad *badEntryError
			if !errors.As(err, &bad) {
				t.Fatalf("err = %v, want a bad entry", err)
			}
			if !strings.Contains(err.Error(), tc.bad) {
				t.Errorf("err = %q, want it to contain %q", err, tc.bad)
			}
		})
	}
}

// A cut archive is a read error, not the commit's fault.
func TestPrefixArchiveCut(t *testing.T) {
	in := makeTar(t, entry{name: "big", body: strings.Repeat("x", 4096), typ: tar.TypeReg})
	err := prefixArchive(io.Discard, bytes.NewReader(in[:2048]), "workspace")
	var bad *badEntryError
	if err == nil || errors.As(err, &bad) {
		t.Fatalf("err = %v, want a read error", err)
	}
}
