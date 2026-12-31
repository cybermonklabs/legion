package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestTheSeedRefusesADispatchBuiltWithoutTheListSeedsMigration: `stack.sh seed --corpus
// dispatch-seed` reads its Dispatch build's tree with common.sh's dispatch_seed_tree before it drops
// the old seed. The list seed writes task_run_starts, which migration 20261224144057 adds, so
// a tree that holds no such migration is refused there, naming it, and a tree that holds it is
// taken.
func TestTheSeedRefusesADispatchBuiltWithoutTheListSeedsMigration(t *testing.T) {
	t.Parallel()
	lt, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		migration bool
	}{{"a tree with the migration", true}, {"a tree without it", false}} {
		t.Run(tc.name, func(t *testing.T) {
			tree := t.TempDir()
			migrations := filepath.Join(tree, "internal", "dispatch", "store", "migrations")
			for _, dir := range []string{filepath.Join(tree, "cmd", "dispatch-seed"), migrations} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(migrations, "20261222010748_artifact_versions_text_form.up.sql"), []byte("select 1;\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.migration {
				if err := os.WriteFile(filepath.Join(migrations, "20261224144057_version_task_run_starts.up.sql"), []byte("select 1;\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			record, err := json.Marshal(map[string]string{"dispatch_src": tree})
			if err != nil {
				t.Fatal(err)
			}
			build := filepath.Join(t.TempDir(), "envoy-dispatch.json")
			if err := os.WriteFile(build, record, 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command("bash", "-c", `source "$1/common.sh" && dispatch_seed_tree "$2"`, "bash", lt, build).CombinedOutput()
			if tc.migration {
				if err != nil || strings.TrimSpace(string(out)) != tree {
					t.Fatalf("a tree with the list seed's migration: %v\n%s", err, out)
				}
				return
			}
			if err == nil || !strings.Contains(string(out), "20261224144057") {
				t.Fatalf("a tree without the list seed's migration: err=%v output=%q, want a refusal naming it", err, out)
			}
		})
	}
}
