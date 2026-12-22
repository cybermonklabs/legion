package modelreplay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFindQuintReadsDeclaredRows(t *testing.T) {
	dir := t.TempDir()
	row := filepath.Join(dir, "quint-row")
	evaluator := filepath.Join(dir, "evaluator-row")
	binary := filepath.Join(dir, "quint")
	home := t.TempDir()
	for _, program := range []struct{ path, script string }{
		{binary, "#!/bin/sh\nprintf '9.8.7\\n'\n"},
		{filepath.Join(home, "rust-evaluator-v6.5.4", "quint_evaluator"), "#!/bin/sh\nexit 0\n"},
	} {
		write(t, program.path, program.script)
		if err := os.Chmod(program.path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, input := range []struct{ path, text string }{
		{row, "quint 9.8.7 digest\n"},
		{evaluator, "quint-evaluator 6.5.4 digest\n"},
	} {
		write(t, input.path, input.text)
	}
	t.Setenv("PATH", dir)
	t.Setenv("QUINT_HOME", home)
	t.Setenv("QUINT_ROW", row)
	t.Setenv("QUINT_EVALUATOR_ROW", evaluator)
	got, err := findQuint(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.version != "9.8.7" || got.evaluator != "6.5.4" {
		t.Fatalf("got pins %s and %s, want the declared rows", got.version, got.evaluator)
	}
}

// An undeclared .bazelversion must not be found in the live checkout above TEST_SRCDIR.
// Without TEST_SRCDIR the walk reaches the same parent marker. A model runner's scratch
// tree outside TEST_SRCDIR still uses its own marker, even with that variable set.
func TestRepoRootStaysInsideTheRunfiles(t *testing.T) {
	// Not parallel: it sets TEST_SRCDIR and changes the working directory.
	top := t.TempDir()
	mkdir := func(path string) string {
		t.Helper()
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	found := func() string {
		t.Helper()
		root, err := RepoRoot()
		if err != nil {
			return "error: " + err.Error()
		}
		return root
	}
	write(t, filepath.Join(top, ".bazelversion"), "")
	runfiles := filepath.Join(top, "bazel-out", "bin", "packages", "envoy", "modelreplay", "fixturelock", "fixturelock_test_", "fixturelock_test.runfiles")
	t.Chdir(mkdir(filepath.Join(runfiles, "_main", "packages", "envoy", "modelreplay", "fixturelock")))

	t.Setenv("TEST_SRCDIR", "")
	if got := found(); got != top {
		t.Fatalf("control, TEST_SRCDIR unset: RepoRoot = %q, want %q", got, top)
	}
	t.Setenv("TEST_SRCDIR", runfiles)
	if got := found(); !strings.HasPrefix(got, "error: ") || !strings.Contains(got, "TEST_SRCDIR "+runfiles) {
		t.Fatalf("runfiles without a marker: RepoRoot = %q, want a refusal naming TEST_SRCDIR %s", got, runfiles)
	}
	mainTree := filepath.Join(runfiles, "_main")
	write(t, filepath.Join(mainTree, ".bazelversion"), "")
	if got := found(); got != mainTree {
		t.Fatalf("runfiles with a marker: RepoRoot = %q, want %q", got, mainTree)
	}

	tree := filepath.Join(top, "tmp", "legion-models-1", "tree-1")
	write(t, filepath.Join(tree, ".bazelversion"), "")
	t.Chdir(mkdir(filepath.Join(tree, "packages", "envoy", "modelreplay", "fixturelock")))
	if got := found(); got != tree {
		t.Fatalf("scratch tree outside TEST_SRCDIR %s: RepoRoot = %q, want %q", runfiles, got, tree)
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
