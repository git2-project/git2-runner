package ciyaml

import (
	"os"
	"path/filepath"
	"testing"
)

// The guide's example files (docs/guide/examples) are what users copy, so
// each must parse exactly as ci-svc parses a pushed .git2-ci.yml.
func TestGuideExamplesAreValid(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("..", "..", "..", "docs", "guide", "examples", "*.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no examples found in docs/guide/examples")
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			t.Parallel()
			content, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := Parse(content)
			if err != nil {
				t.Fatalf("%s is not a valid .git2-ci.yml: %v", f, err)
			}
			if len(cfg.Jobs) == 0 {
				t.Fatalf("%s has no jobs", f)
			}
		})
	}
}
