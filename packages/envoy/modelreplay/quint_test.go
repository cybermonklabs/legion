package modelreplay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Under Bazel the walk for the Quint pins stops at the root of the test's runfiles (TEST_SRCDIR):
// above it, a test run outside the sandbox reaches the execroot's links into the live checkout,
// whose manifest no target declares. The tree here holds a whole manifest at its top, where those
// links would put one, and runfiles below it:
//   - the control, with TEST_SRCDIR unset: the walk from the runfiles reaches that manifest, so the
//     next case fails if the walk climbs past the runfiles;
//   - the runfiles lack the excerpt: the walk refuses, naming TEST_SRCDIR;
//   - the runfiles hold it: the walk finds it, and the root it answers is the runfiles' main tree;
//   - a scratch tree outside the runfiles, with TEST_SRCDIR still set, as the models command runs a
//     model's Go test: the walk reaches the tree's own manifest, and the tree is the root.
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
		root, pins, err := RepoRoot()
		if err != nil {
			return "error: " + err.Error()
		}
		return root + " " + pins
	}
	live := filepath.Join(top, ".github", "ci-tools.yaml")
	write(t, live, "tools:\n")
	runfiles := filepath.Join(top, "bazel-out", "bin", "packages", "envoy", "modelreplay", "fixturelock", "fixturelock_test_", "fixturelock_test.runfiles")
	t.Chdir(mkdir(filepath.Join(runfiles, "_main", "packages", "envoy", "modelreplay", "fixturelock")))

	t.Setenv("TEST_SRCDIR", "")
	if got, want := found(), top+" "+live; got != want {
		t.Fatalf("control, TEST_SRCDIR unset: RepoRoot = %q, want the manifest above the runfiles, %q", got, want)
	}
	t.Setenv("TEST_SRCDIR", runfiles)
	if got := found(); !strings.HasPrefix(got, "error: ") || !strings.Contains(got, "TEST_SRCDIR "+runfiles) {
		t.Fatalf("runfiles without the excerpt: RepoRoot = %q, want a refusal naming TEST_SRCDIR %s rather than the manifest above them", got, runfiles)
	}
	mainTree := filepath.Join(runfiles, "_main")
	excerpt := filepath.Join(mainTree, pinFiles[0])
	write(t, excerpt, "tools:\n")
	if got, want := found(), mainTree+" "+excerpt; got != want {
		t.Fatalf("runfiles with the excerpt: RepoRoot = %q, want %q", got, want)
	}

	tree := filepath.Join(top, "tmp", "legion-models-1", "tree-1")
	treeManifest := filepath.Join(tree, ".github", "ci-tools.yaml")
	write(t, treeManifest, "tools:\n")
	t.Chdir(mkdir(filepath.Join(tree, "packages", "envoy", "modelreplay", "fixturelock")))
	if got, want := found(), tree+" "+treeManifest; got != want {
		t.Fatalf("a scratch tree outside the runfiles, TEST_SRCDIR %s: RepoRoot = %q, want the tree's manifest, %q", runfiles, got, want)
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
