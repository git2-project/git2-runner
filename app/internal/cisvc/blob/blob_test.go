package blob

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenUsesTheCIPrefix(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	b, err := Open(t.Context(), "file:///"+strings.TrimPrefix(filepath.ToSlash(dir), "/"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	if err := b.WriteAll(t.Context(), "artifacts/x", []byte("hi"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ci", "artifacts", "x")); err != nil {
		t.Errorf("the object is not under ci/: %v", err)
	}
}

func TestOpenRefusesOtherSchemesWithoutQuotingTheURL(t *testing.T) {
	t.Parallel()
	for _, u := range []string{"gs://bucket", "http://minio.internal:9000/b", "::"} {
		_, err := Open(t.Context(), u)
		if err == nil {
			t.Errorf("%q opened", u)
			continue
		}
		if strings.Contains(err.Error(), "internal") {
			t.Errorf("%q: the error quotes the URL: %v", u, err)
		}
	}
}

func TestFileURLsWriteTheirTemporaryFilesInTheBucket(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"file:///var/lib/git2/bucket":        "file:///var/lib/git2/bucket?create_dir=true&no_tmp_dir=true",
		"file:///b?no_tmp_dir=&create_dir=1": "file:///b?create_dir=1&no_tmp_dir=",
		"s3://git2?region=eu-central-1":      "s3://git2?region=eu-central-1",
	} {
		u, err := url.Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := withDefaults(u).String(); got != want {
			t.Errorf("withDefaults(%q) = %q, want %q", in, got, want)
		}
	}
}

// A bucket directory that does not exist yet is created.
func TestOpenCreatesTheDirectory(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "not", "yet")
	b, err := Open(t.Context(), "file:///"+strings.TrimPrefix(filepath.ToSlash(dir), "/"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	if err := b.WriteAll(t.Context(), "x", []byte("hi"), nil); err != nil {
		t.Fatal(err)
	}
}
