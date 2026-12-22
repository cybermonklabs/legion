package modelreplay

import (
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

func TestFindQuintRefusesVersionNotPinnedInYAML(t *testing.T) {
	// Not parallel: it replaces PATH and QUINT_VERSION for the whole process (t.Setenv below).
	_, pins, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	pinned, _, err := readQuintPins(pins)
	if err != nil {
		t.Fatal(err)
	}
	actual := "99.1.2"
	if actual == pinned {
		actual = "99.1.3"
	}

	bin := t.TempDir()
	binary := filepath.Join(bin, "quint")
	if err := testexec.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' '"+actual+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("QUINT_VERSION", actual)

	_, err = findQuint(t.Context())
	if err == nil || !strings.Contains(err.Error(), `--version gave "`+actual+`", want pinned Quint `+pinned) {
		t.Fatalf("findQuint with QUINT_VERSION=%s: %v; want a mismatch naming %s and %s", actual, err, actual, pinned)
	}
}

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
		root, pins, err := repoRoot()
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
		t.Fatalf("control, TEST_SRCDIR unset: repoRoot = %q, want the manifest above the runfiles, %q", got, want)
	}
	t.Setenv("TEST_SRCDIR", runfiles)
	if got := found(); !strings.HasPrefix(got, "error: ") || !strings.Contains(got, "TEST_SRCDIR "+runfiles) {
		t.Fatalf("runfiles without the excerpt: repoRoot = %q, want a refusal naming TEST_SRCDIR %s rather than the manifest above them", got, runfiles)
	}
	mainTree := filepath.Join(runfiles, "_main")
	excerpt := filepath.Join(mainTree, pinFiles[0])
	write(t, excerpt, "tools:\n")
	if got, want := found(), mainTree+" "+excerpt; got != want {
		t.Fatalf("runfiles with the excerpt: repoRoot = %q, want %q", got, want)
	}

	tree := filepath.Join(top, "tmp", "legion-models-1", "tree-1")
	treeManifest := filepath.Join(tree, ".github", "ci-tools.yaml")
	write(t, treeManifest, "tools:\n")
	t.Chdir(mkdir(filepath.Join(tree, "packages", "envoy", "modelreplay", "fixturelock")))
	if got, want := found(), tree+" "+treeManifest; got != want {
		t.Fatalf("a scratch tree outside the runfiles, TEST_SRCDIR %s: repoRoot = %q, want the tree's manifest, %q", runfiles, got, want)
	}
}

func TestQuintRunReplaysCounter(t *testing.T) {
	t.Parallel()
	traces := Quint(t).Run(t, RunOptions{
		Main: "packages/envoy/modelreplay/testdata/counter.qnt",
		Seed: "0x1234", Traces: 2, Samples: 2, Steps: 4,
	})
	for _, trace := range traces {
		t.Run(trace.Name, func(t *testing.T) {
			if len(trace.States) < 2 {
				t.Fatal("trace did not exercise a counter step")
			}
			var count int64
			Replay(t, trace, func(state State) error {
				switch state.Action {
				case "init":
					count = 0
				case "step":
					pick, _ := state.NondetPicks["delta"].(Variant)
					delta, ok := pick.Value.(*big.Int)
					if pick.Tag != "Some" || !ok || !delta.IsInt64() {
						return fmt.Errorf("expected an integer delta pick, got %v", state.NondetPicks["delta"])
					}
					count += delta.Int64()
				default:
					return fmt.Errorf("unexpected action %q", state.Action)
				}
				want, ok := state.Vars["count"].(*big.Int)
				if !ok || !want.IsInt64() || count != want.Int64() {
					return fmt.Errorf("Go counter = %d, Quint counter = %v", count, state.Vars["count"])
				}
				return nil
			})
		})
	}
}

func TestQuintRunReturnsInvariantCounterexample(t *testing.T) {
	// Both runs use the same cache and otherwise identical options. The first
	// is the control: without the invariant the counter takes all four steps.
	t.Setenv(TraceCacheEnv, t.TempDir())
	q := Quint(t)
	opts := RunOptions{
		Main: "packages/envoy/modelreplay/testdata/counter.qnt",
		Seed: "0x1234", Traces: 1, Samples: 1, Steps: 4,
	}
	control := q.Run(t, opts)
	if len(control) != 1 || len(control[0].States) != 5 {
		t.Fatalf("unconstrained counter: want one trace with init and four steps, got %+v", control)
	}
	opts.Invariant = "count == 0"
	witness := q.Run(t, opts)
	if len(witness) != 1 || len(witness[0].States) != 2 {
		t.Fatalf("count == 0: want the two-state counterexample, got %+v", witness)
	}
	last := witness[0].States[1]
	if count, ok := last.Vars["count"].(*big.Int); last.Action != "step" || !ok || count.Sign() <= 0 {
		t.Fatalf("counterexample did not violate count == 0: %+v", last)
	}
}
