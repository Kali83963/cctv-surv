package store

import (
	"io/fs"
	"strings"
	"testing"
)

// REQ-001-4: statements split on `--;;` lines; comment-only chunks are dropped.
func TestSplitStatements(t *testing.T) {
	in := "-- header\nCREATE TABLE a (x int)\n--;;\n\n--;;\nSELECT 1;\n  --;;  \n-- only a comment\n"
	got := SplitStatements(in)
	if len(got) != 2 || !strings.HasPrefix(got[0], "-- header\nCREATE TABLE a") || got[1] != "SELECT 1;" {
		t.Fatalf("unexpected split: %q", got)
	}
}

// REQ-001-4: every embedded migration splits into non-empty statements.
func TestEmbeddedMigrationsSplit(t *testing.T) {
	names, _ := fs.Glob(migrationsFS, "migrations/*.sql")
	if len(names) < 2 {
		t.Fatalf("expected migrations, got %v", names)
	}
	for _, n := range names {
		b, _ := migrationsFS.ReadFile(n)
		sts := SplitStatements(string(b))
		if len(sts) == 0 {
			t.Fatalf("%s: no statements", n)
		}
		for _, s := range sts {
			if strings.Count(s, "CREATE MATERIALIZED VIEW") > 1 {
				t.Fatalf("%s: continuous aggregates must be in separate statements", n)
			}
		}
	}
}
