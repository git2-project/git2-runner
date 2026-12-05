package blob

import (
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
