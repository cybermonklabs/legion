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

// A merged-range run (a merge group, a manual main run) checks each registry entry against its
// parent, not the whole group's tip against its base. A head run (a pull request, any other run CI
// names) and a local run still check the whole branch: committing the map before the mechanical
// move is valid, but adding an unrelated edit after the move is not. A run CI names reads its
// range from REGISTRY_BASE_SHA and REGISTRY_HEAD_SHA, never from origin/main, which these rows point
// at another commit; a local run reads origin/main and the checkout's head.
func TestRegistryReportChecksAMergeGroupByEntryAndABranchByItsHead(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	dir := testrepo.Init(t, map[string]string{
		"go.mod":                "module example.com/m\n\ngo 1.27\n",
		"internal/asks/asks.go": "package asks\n\nfunc Followers() int { return 1 }\n",
		"api/api.go":            "package api\n\nimport \"example.com/m/internal/asks\"\n\nvar N = asks.Followers()\n",
		"README.md":             "readme\n",
	})
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	mainTip := testrepo.Git(t, dir, "rev-parse", "HEAD")
	registry := manifest.RegistryDir + "/" + asksMoveID
	commitOn := func(parent string, files map[string]string, message string) string {
		t.Helper()
		testrepo.Git(t, dir, "checkout", "-q", "--detach", parent)
		return testrepo.Commit(t, dir, files, nil, message)
	}

	move := testrepo.MoveCommit(t, r, mainTip, asksMove())
	unrelated := commitOn(move, map[string]string{"README.md": "another pull request\n"}, "an unrelated entry")
	// One commit that holds the move and an edit of README.md: the move's tree staged on main's
	// tip, and the edit committed with it.
	testrepo.Git(t, dir, "checkout", "-q", "--detach", move)
	testrepo.Git(t, dir, "reset", "-q", "--soft", mainTip)
	mixed := testrepo.Commit(t, dir, map[string]string{"README.md": "edited with the move\n"}, nil, "a move with an unrelated edit")
	mapText := testrepo.Show(t, dir, move, registry+"/manifest.json") + "\n"
	editsMerged := commitOn(move, map[string]string{registry + "/manifest.json": mapText + "\n"}, "an edit of a merged map")
	malformed := commitOn(mainTip, map[string]string{manifest.RegistryDir + "/20261201130000-broken/manifest.json": "{\n"}, "a malformed map")
	// A move branch made as tools/moves/README.md says: the map committed alone, then the files
	// the map makes.
	mapAlone := commitOn(mainTip, map[string]string{registry + "/manifest.json": mapText}, "the map alone")
	branch := testrepo.MoveCommit(t, r, mapAlone, asksMove())
	before := commitOn(mainTip, map[string]string{"README.md": "before the move\n"}, "an entry before the move")
	moveAfter := testrepo.MoveCommit(t, r, before, asksMove())
	around := commitOn(moveAfter, map[string]string{"README.md": "after the move\n"}, "an entry after the move")
	// Merges that integrate the move's pull request, or the move with an unrelated edit, and
	// another pull request at once, as `jj new main A B` does.
	another := commitOn(mainTip, map[string]string{"OTHER.md": "another pull request\n"}, "another pull request")
	integrate := func(pullRequest string) string {
		t.Helper()
		tree := testrepo.Git(t, dir, "merge-tree", "--write-tree", pullRequest, another)
		merge, err := r.CommitTree(ctx, nil, tree, []string{mainTip, pullRequest, another}, "an integration merge\n")
		if err != nil {
			t.Fatal(err)
		}
		return merge
	}
	integration, mixedIntegration := integrate(move), integrate(mixed)

	asks := []string{asksMoveID}
	for _, tc := range []struct {
		name, mode       string
		originMain, head string   // the range: the base and the commit HEAD names
		moves            []string // the maps the run checks
		problem          string   // a path the run's one problem names, or none
		refusal          string   // the kind of the refusal the run returns instead, or none
	}{
		{name: "a merge group of the move's entry and then another pull request's", mode: "merged-range", originMain: mainTip, head: unrelated, moves: asks},
		{name: "a merge group with unrelated entries before and after the move", mode: "merged-range", originMain: mainTip, head: around, moves: asks},
		{name: "a merge group whose merge integrates the move's pull request and another", mode: "merged-range", originMain: mainTip, head: integration, moves: asks},
		{name: "a merge group whose merge integrates the move with an unrelated edit and another pull request", mode: "merged-range", originMain: mainTip, head: mixedIntegration, moves: asks, problem: "README.md"},
		{name: "a merge group entry that is the move with an unrelated edit", mode: "merged-range", originMain: mainTip, head: mixed, moves: asks, problem: "README.md"},
		{name: "a merge group entry that edits a map main has merged", mode: "merged-range", originMain: move, head: editsMerged, problem: registry + "/manifest.json"},
		{name: "a merge group entry that adds a malformed map", mode: "merged-range", originMain: mainTip, head: malformed, refusal: "bad-move-map"},
		{name: "a pull request whose branch commits its map before the move", mode: "head", originMain: mainTip, head: branch, moves: asks},
		{name: "a local run on that branch", originMain: mainTip, head: branch, moves: asks},
		{name: "a pull request whose branch adds an unrelated commit after its move", mode: "head", originMain: mainTip, head: unrelated, moves: asks, problem: "README.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setRange(t, tc.mode, tc.originMain, tc.head)
			originMain := tc.originMain
			if tc.mode != "" {
				originMain = malformed
			}
			testrepo.Git(t, dir, "update-ref", "refs/remotes/origin/main", originMain)
			testrepo.Git(t, dir, "checkout", "-q", "--detach", tc.head)
			report, err := registryReport(ctx)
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
			if report.Head != tc.head || report.Base != tc.originMain || !slices.Equal(report.Moves, tc.moves) {
				t.Fatalf("registryReport checked maps %v at %s against %s; want %v at %s against %s", report.Moves, report.Head, report.Base, tc.moves, tc.head, tc.originMain)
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

func TestRegistryReportPreservesRangeHistoryAndReadFailures(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	dir := testrepo.Init(t, map[string]string{"README.md": "base\n"})
	mainTip := testrepo.Git(t, dir, "rev-parse", "HEAD")
	side := testrepo.Commit(t, dir, map[string]string{"README.md": "side\n"}, nil, "a side commit")
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	// The supplied base is an ancestor only through the second parent, not on the range's
	// first-parent line. Head validation alone would accept this history with no moves.
	head, err := r.CommitTree(ctx, nil, mainTip+"^{tree}", []string{mainTip, side}, "a merge\n")
	if err != nil {
		t.Fatal(err)
	}
	testrepo.Git(t, dir, "checkout", "-q", "--detach", head)
	t.Chdir(dir)

	setRange(t, "merged-range", side, head)
	_, err = registryReport(ctx)
	var refusal *refuse.Refusal
	if !errors.As(err, &refusal) || refusal.Kind != "base-not-first-parent" {
		t.Fatalf("registryReport with a second-parent base = %v; want base-not-first-parent", err)
	}

	const missing = "0123456789abcdef0123456789abcdef01234567"
	for _, mode := range []string{"head", "merged-range"} {
		setRange(t, mode, missing, head)
		if _, err := registryReport(ctx); err == nil || !strings.Contains(err.Error(), missing) {
			t.Fatalf("registryReport of a %s range from a base the checkout lacks = %v; want a read failure naming %s", mode, err, missing)
		}
	}
}

// A run that names a mode names its whole range and a mode the check has, and in head mode the
// head it names is the one the checkout stands on: anything else fails, and checks no map.
func TestRegistryReportRefusesARangeItCannotHoldTheCheckoutTo(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	dir := testrepo.Init(t, map[string]string{"README.md": "base\n"})
	mainTip := testrepo.Git(t, dir, "rev-parse", "HEAD")
	head := testrepo.Commit(t, dir, map[string]string{"README.md": "head\n"}, nil, "a commit")
	t.Chdir(dir)
	for _, tc := range []struct{ mode, base, head, names string }{
		{"merged-range", "", head, `.github/scripts/ci-leg.sh sets both from the selection`},
		{"merged-range", "", head, "REGISTRY_BASE_SHA=$(git merge-base HEAD origin/main)"},
		{"head", mainTip, "", "REGISTRY_HEAD_SHA"},
		{"first-parent", mainTip, head, `REGISTRY_MODE is "first-parent"`},
		{"head", mainTip, mainTip, "the checkout's head is " + head},
	} {
		setRange(t, tc.mode, tc.base, tc.head)
		if report, err := registryReport(ctx); err == nil || !strings.Contains(err.Error(), tc.names) {
			t.Errorf("registryReport of mode %q, base %q and head %q = %+v, %v; want a failure naming %s", tc.mode, tc.base, tc.head, report, err, tc.names)
		}
	}
}

// setRange gives the test the range a CI run names (REGISTRY_MODE, REGISTRY_BASE_SHA and
// REGISTRY_HEAD_SHA), or, with no mode, none of the three, as a local run has.
func setRange(t *testing.T, mode, base, head string) {
	t.Helper()
	for name, value := range map[string]string{"REGISTRY_MODE": mode, "REGISTRY_BASE_SHA": base, "REGISTRY_HEAD_SHA": head} {
		t.Setenv(name, value)
		if mode == "" {
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// childTest runs the tests run names in a child of this binary, with none of this run's no-base
// fact, range inputs or registry history (historyFacts) and with the variables given, and returns
// its verbose output.
func childTest(t *testing.T, run string, env ...string) (string, error) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run="+run, "-test.v", "-test.count=1")
	inputs := []string{"CI_COMPARISON_KIND=", "REGISTRY_MODE=", "REGISTRY_BASE_SHA=", "REGISTRY_HEAD_SHA=", historyFacts + "="}
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(variable string) bool {
		return slices.ContainsFunc(inputs, func(input string) bool { return strings.HasPrefix(variable, input) })
	}), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// With the no-base fact, CI_COMPARISON_KIND=none, TestRegistryMoves skips and reads no history,
// whatever range the environment names: stand-ins for git and jj, first on PATH, log every run
// and fail, and the fact leaves their log empty, where the same test without it runs them. The
// fact of another value fails the test.
func TestRegistryMovesWithNoBase(t *testing.T) {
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
	for _, event := range [][]string{nil, {"REGISTRY_MODE=merged-range", "REGISTRY_BASE_SHA=0123456789abcdef0123456789abcdef01234567", "REGISTRY_HEAD_SHA=89abcdef0123456789abcdef0123456789abcdef"}} {
		out, err := childTest(t, "^TestRegistryMoves$", append(append(standIns, event...), "CI_COMPARISON_KIND=none")...)
		if err != nil || !strings.Contains(out, "--- SKIP: TestRegistryMoves ") || !strings.Contains(out, "this run has no base (CI_COMPARISON_KIND=none)") {
			t.Fatalf("TestRegistryMoves with no base and %q = %v, want a skip naming the missing base:\n%s", event, err, out)
		}
		if got := runs(); got != "" {
			t.Fatalf("TestRegistryMoves with no base and %q ran git or jj:\n%s", event, got)
		}
	}
	if out, err := childTest(t, "^TestRegistryMoves$", standIns...); err == nil || runs() == "" {
		t.Fatalf("TestRegistryMoves with no fact = %v and ran no stand-in, so the stand-ins prove nothing:\n%s", err, out)
	}
	for _, kind := range []string{"commit", "", "NONE"} {
		out, err := childTest(t, "^TestRegistryMoves$", append(standIns, "CI_COMPARISON_KIND="+kind)...)
		if err == nil || !strings.Contains(out, "--- FAIL: TestRegistryMoves ") || !strings.Contains(out, "CI_COMPARISON_KIND is \""+kind+"\"") {
			t.Errorf("TestRegistryMoves with CI_COMPARISON_KIND %q = %v, want a failure naming it:\n%s", kind, err, out)
		}
	}
}
