package db_test

import (
	"testing"

	"github.com/git2-project/git2-runner/app/internal/cisvc/db"
	"github.com/git2-project/git2-runner/app/internal/cisvc/testdb"
)

func TestHasTable(t *testing.T) {
	pool := testdb.Open(t, testdb.Direct)
	for table, want := range map[string]bool{
		db.OptionalTables[0]: true, // the tests apply every migration, 013 included
		"ci_svc.jobs":        true,
		"ci_svc.no_such":     false,
	} {
		got, err := db.HasTable(t.Context(), pool, table)
		if err != nil || got != want {
			t.Errorf("HasTable(%q) = %v, %v; want %v", table, got, err, want)
		}
	}
	// The schema check no longer needs the optional table.
	if err := db.CheckSchema(t.Context(), pool); err != nil {
		t.Errorf("CheckSchema: %v", err)
	}
}
