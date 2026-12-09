package registry_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// asksMoveID names the scratch move: internal/asks renamed to internal/modules/asks, with the
// import of its one caller, api/api.go, rewritten.
const asksMoveID = "20261201120000-asks"

func asksMove() manifest.Manifest {
	return manifest.Manifest{
		ID: asksMoveID, Kind: manifest.FileRename,
		Sources: []string{"internal/asks"}, Destinations: []string{"internal/modules/asks"},
		Writes: []string{"internal/asks", "internal/modules/asks", "api"},
	}
}

// Merge groups and manual main runs check each registry entry against its parent, not the whole
// group's tip against its base. Ordinary runs still check the whole branch: committing the map
// before the mechanical move is valid, but adding an unrelated edit after the move is not. Each
// case declares the base, the normalized mode and the head as the changes job writes them into
// the shard plan for its kind of run (merged-range for a merge group and a dispatch of main, head
// otherwise); a local run declares none and checks its head against origin/main.
func TestRegistryReportChecksAMergeGroupByEntryAndABranchByItsHead(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	root, mainTip := baseHelperRepo(t, map[string]string{
		"go.mod":                           "module example.com/m\n\ngo 1.27\n",
		"internal/asks/asks.go":            "package asks\n\nfunc Followers() int { return 1 }\n",
		"api/api.go":                       "package api\n\nimport \"example.com/m/internal/asks\"\n\nvar N = asks.Followers()\n",
		"README.md":                        "readme\n",
		"tools/moves/registry/fixture.txt": "registry fixture\n",
	})
	dir := filepath.Join(root, "tools/moves/registry")
	r, err := gitx.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	registry := manifest.RegistryDir + "/" + asksMoveID
	commitOn := func(parent string, files map[string]string, message string) string {
		t.Helper()
		testrepo.Git(t, root, "checkout", "-q", "--detach", parent)
		return testrepo.Commit(t, root, files, nil, message)
	}

	move := testrepo.MoveCommit(t, r, mainTip, asksMove())
	unrelated := commitOn(move, map[string]string{"README.md": "another pull request\n"}, "an unrelated entry")
	// One commit that holds the move and an edit of README.md: the move's tree staged on main's
	// tip, and the edit committed with it.
	testrepo.Git(t, root, "checkout", "-q", "--detach", move)
	testrepo.Git(t, root, "reset", "-q", "--soft", mainTip)
	mixed := testrepo.Commit(t, root, map[string]string{"README.md": "edited with the move\n"}, nil, "a move with an unrelated edit")
	mapText := testrepo.Show(t, root, move, registry+"/manifest.json") + "\n"
	editsMerged := commitOn(move, map[string]string{registry + "/manifest.json": mapText + "\n"}, "an edit of a merged map")
	malformed := commitOn(mainTip, map[string]string{manifest.RegistryDir + "/20261201130000-broken/manifest.json": "{\n"}, "a malformed map")
	// A move branch made as tools/moves/README.md says: the map committed alone, then the files
	// the map makes.
	mapAlone := commitOn(mainTip, map[string]string{registry + "/manifest.json": mapText}, "the map alone")
	branch := testrepo.MoveCommit(t, r, mapAlone, asksMove())
	before := commitOn(mainTip, map[string]string{"README.md": "before the move\n"}, "an entry before the move")
	moveAfter := testrepo.MoveCommit(t, r, before, asksMove())
	around := commitOn(moveAfter, map[string]string{"README.md": "after the move\n"}, "an entry after the move")

	asks := []string{asksMoveID}
	for _, tc := range []struct {
		name       string
		local      bool     // a local run: no declared input, its head checked against origin/main
		mode       string   // the declared REGISTRY_MODE of a CI run
		base, head string   // the declared base (origin/main for a local run) and the checked head
		moves      []string // the maps the run checks
		problem    string   // a path the run's one problem names, or none
		refusal    string   // the kind of the refusal the run returns instead, or none
	}{
		{name: "a merge group, or a manual run on main, of the move's entry and then another pull request's", mode: "merged-range", base: mainTip, head: unrelated, moves: asks},
		{name: "a merge group with unrelated entries before and after the move", mode: "merged-range", base: mainTip, head: around, moves: asks},
		{name: "a merge group entry that is the move with an unrelated edit", mode: "merged-range", base: mainTip, head: mixed, moves: asks, problem: "README.md"},
		{name: "a merge group entry that edits a map main has merged", mode: "merged-range", base: move, head: editsMerged, problem: registry + "/manifest.json"},
		{name: "a merge group entry that adds a malformed map", mode: "merged-range", base: mainTip, head: malformed, refusal: "bad-move-map"},
		{name: "a pull request, or a manual run on a move branch, whose branch commits its map before the move", mode: "head", base: mainTip, head: branch, moves: asks},
		{name: "a local run on that branch", local: true, base: mainTip, head: branch, moves: asks},
		{name: "a pull request whose branch adds an unrelated commit after its move", mode: "head", base: mainTip, head: unrelated, moves: asks, problem: "README.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testrepo.Git(t, root, "checkout", "-q", "--detach", tc.head)
			if tc.local {
				testrepo.Git(t, root, "update-ref", "refs/remotes/origin/main", tc.base)
				t.Setenv("CI_BASE_SHA", "")
				if err := os.Unsetenv("CI_BASE_SHA"); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Setenv("CI_BASE_SHA", tc.base)
				t.Setenv("REGISTRY_MODE", tc.mode)
				t.Setenv("REGISTRY_HEAD_SHA", tc.head)
			}

			report, err := registryReport(ctx, dir)
			if tc.refusal != "" {
				var refusal *refuse.Refusal
				if !errors.As(err, &refusal) || refusal.Kind != tc.refusal {
					t.Fatalf("registryReport = %+v, %v; want a %s refusal", report, err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("registryReport could not check the history: %v", err)
			}
			if report.Head != tc.head || report.Base != tc.base || !slices.Equal(report.Moves, tc.moves) {
				t.Fatalf("registryReport checked maps %v at %s against %s; want %v at %s against %s", report.Moves, report.Head, report.Base, tc.moves, tc.head, tc.base)
			}
			if tc.problem == "" && len(report.Problems) != 0 {
				t.Fatalf("registryReport refused a valid history: %v", report.Problems)
			}
			if tc.problem != "" && (len(report.Problems) != 1 || !strings.Contains(report.Problems[0].Error(), tc.problem)) {
				t.Fatalf("registryReport found problems %v; want one naming %s", report.Problems, tc.problem)
			}
		})
	}
}

// The committed-range mode refuses a declared base off the head's first-parent line, and a base
// the checkout cannot read fails the check rather than pass having checked nothing.
func TestRegistryReportPreservesRangeHistoryAndReadFailures(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	root, mainTip := baseHelperRepo(t, map[string]string{
		"README.md":                        "base\n",
		"tools/moves/registry/fixture.txt": "registry fixture\n",
	})
	dir := filepath.Join(root, "tools/moves/registry")
	side := testrepo.Commit(t, root, map[string]string{"README.md": "side\n"}, nil, "a side commit")
	r, err := gitx.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	// The declared base is an ancestor only through the second parent, not on the range's
	// first-parent line. Head validation alone would accept this history with no moves.
	head, err := r.CommitTree(ctx, nil, mainTip+"^{tree}", []string{mainTip, side}, "a merge\n")
	if err != nil {
		t.Fatal(err)
	}
	testrepo.Git(t, root, "checkout", "-q", "--detach", head)
	t.Setenv("REGISTRY_MODE", "merged-range")
	t.Setenv("REGISTRY_HEAD_SHA", head)
	t.Setenv("CI_BASE_SHA", side)
	_, err = registryReport(ctx, dir)
	var refusal *refuse.Refusal
	if !errors.As(err, &refusal) || refusal.Kind != "base-not-first-parent" {
		t.Fatalf("registryReport with a second-parent base = %v; want base-not-first-parent", err)
	}

	// No commit the checkout holds or its origin answers: edited-migrations-base.sh cannot read it.
	t.Setenv("CI_BASE_SHA", strings.Repeat("0", 40))
	if _, err := registryReport(ctx, dir); err == nil || !strings.Contains(err.Error(), "CI_BASE_SHA") {
		t.Fatalf("registryReport with an unreadable base = %v; want a read failure naming CI_BASE_SHA", err)
	}
}

// childTest runs the tests run names in a child of this binary, with none of this run's base,
// no-base or registry inputs and with the variables given, and returns its verbose output.
func childTest(t *testing.T, run string, env ...string) (string, error) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run="+run, "-test.v", "-test.count=1")
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(variable string) bool {
		for _, name := range []string{"CI_BASE_SHA=", "CI_COMPARISON_KIND=", "REGISTRY_MODE=", "REGISTRY_HEAD_SHA="} {
			if strings.HasPrefix(variable, name) {
				return true
			}
		}
		return false
	}), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// With the no-base fact of a local plan, CI_COMPARISON_KIND=none, TestRegistryMoves skips and
// reads no history: stand-ins for git and jj, first on PATH, log every run and fail, and the
// fact leaves their log empty, where the same test without it runs them. The fact of another
// value, or beside CI_BASE_SHA, fails the test. A fixture test of this package, which declares
// its own inputs, still runs and passes under the fact.
func TestRegistryMovesWithNoBase(t *testing.T) {
	if _, set := os.LookupEnv("CI_COMPARISON_KIND"); set {
		t.Skip("this run carries CI_COMPARISON_KIND itself; TestRegistryMovesWithNoBase sets it for its children")
	}
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "runs.log")
	for _, tool := range []string{"git", "jj"} {
		if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\necho \"$0 $*\" >> \"$STAND_IN_LOG\"\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	standIns := []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "STAND_IN_LOG=" + log}
	runs := func() string {
		raw, err := os.ReadFile(log)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return string(raw)
	}
	out, err := childTest(t, "^TestRegistryMoves$", append(standIns, "CI_COMPARISON_KIND=none")...)
	if err != nil || !strings.Contains(out, "--- SKIP: TestRegistryMoves ") {
		t.Fatalf("TestRegistryMoves with no base = %v, want a skip:\n%s", err, out)
	}
	if got := runs(); got != "" {
		t.Fatalf("TestRegistryMoves with no base ran git or jj:\n%s", got)
	}
	if out, err := childTest(t, "^TestRegistryMoves$", standIns...); err == nil || runs() == "" {
		t.Fatalf("TestRegistryMoves with no fact = %v and ran no stand-in, so the stand-ins prove nothing:\n%s", err, out)
	}
	for _, env := range [][]string{
		{"CI_COMPARISON_KIND=commit"},
		{"CI_COMPARISON_KIND="},
		{"CI_COMPARISON_KIND=none", "CI_BASE_SHA=" + strings.Repeat("0", 40)},
	} {
		if out, err := childTest(t, "^TestRegistryMoves$", append(env, standIns...)...); err == nil || !strings.Contains(out, "--- FAIL: TestRegistryMoves ") {
			t.Errorf("TestRegistryMoves with %q = %v, want a failure:\n%s", env, err, out)
		}
	}
	const fixture = "TestRegistryReportPreservesRangeHistoryAndReadFailures"
	if out, err := childTest(t, "^"+fixture+"$", "CI_COMPARISON_KIND=none"); err != nil || !strings.Contains(out, "--- PASS: "+fixture+" ") {
		t.Errorf("%s under the no-base fact = %v, want a pass:\n%s", fixture, err, out)
	}
}
