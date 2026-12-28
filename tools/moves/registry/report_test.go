package registry_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/check"
	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/refuse"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
)

const asksMoveID = "20261201120000-asks"

func asksMove() manifest.Manifest {
	return manifest.Manifest{
		ID: asksMoveID, Kind: manifest.FileRename,
		Sources: []string{"internal/asks"}, Destinations: []string{"internal/modules/asks"},
		Writes: []string{"internal/asks", "internal/modules/asks", "api"},
	}
}

func TestRegistryReportChecksAMergeGroupByEntryAndABranchByItsHead(t *testing.T) {
	t.Parallel()
	projector := fixtureProjector(t)
	ctx := testrepo.Context(context.Background())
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
	mainTip := testrepo.Git(t, dir, "rev-parse", "HEAD")
	registry := manifest.RegistryDir + "/" + asksMoveID
	commitOn := func(parent string, files map[string]string, message string) string {
		t.Helper()
		testrepo.Git(t, dir, "checkout", "-q", "--detach", parent)
		return testrepo.Commit(t, dir, files, nil, message)
	}

	move := testrepo.MoveCommit(t, r, mainTip, asksMove())
	unrelated := commitOn(move, map[string]string{"README.md": "another pull request\n"}, "an unrelated entry")
	testrepo.Git(t, dir, "checkout", "-q", "--detach", move)
	testrepo.Git(t, dir, "reset", "-q", "--soft", mainTip)
	mixed := testrepo.Commit(t, dir, map[string]string{"README.md": "edited with the move\n"}, nil, "a move with an unrelated edit")
	mapText := testrepo.Show(t, dir, move, registry+"/manifest.json") + "\n"
	editsMerged := commitOn(move, map[string]string{registry + "/manifest.json": mapText + "\n"}, "an edit of a merged map")
	malformed := commitOn(mainTip, map[string]string{manifest.RegistryDir + "/20261201130000-broken/manifest.json": "{\n"}, "a malformed map")
	mapAlone := commitOn(mainTip, map[string]string{registry + "/manifest.json": mapText}, "the map alone")
	branch := testrepo.MoveCommit(t, r, mapAlone, asksMove())
	before := commitOn(mainTip, map[string]string{"README.md": "before the move\n"}, "an entry before the move")
	moveAfter := testrepo.MoveCommit(t, r, before, asksMove())
	around := commitOn(moveAfter, map[string]string{"README.md": "after the move\n"}, "an entry after the move")
	const earlierID = "20261201110000-asks-copy"
	both := commitOn(branch, map[string]string{
		manifest.RegistryDir + "/" + earlierID + "/manifest.json": strings.ReplaceAll(mapText, asksMoveID, earlierID),
	}, "a second map on the branch")
	merge, err := r.CommitTree(ctx, nil, both+"^{tree}", []string{mainTip, both}, "merge both maps\n")
	if err != nil {
		t.Fatal(err)
	}
	octopus, err := r.CommitTree(ctx, nil, branch+"^{tree}", []string{mainTip, before, branch}, "merge one move from a third parent\n")
	if err != nil {
		t.Fatal(err)
	}

	asks := []string{asksMoveID}
	for _, tc := range []struct {
		name, mode       string
		originMain, head string
		moves            []string
		problem          string
		refusal          string
		problems         int
	}{
		{name: "a merge group of the move's entry and then another pull request's", mode: "merged-range", originMain: mainTip, head: unrelated, moves: asks},
		{name: "a merge group with unrelated entries before and after the move", mode: "merged-range", originMain: mainTip, head: around, moves: asks},
		{name: "a merge orders two maps by its second parent", mode: "merged-range", originMain: mainTip, head: merge,
			moves: []string{asksMoveID, earlierID}, problem: "outside the map", problems: 2},
		{name: "a three-parent merge regenerates its move against the first parent's complete tree", mode: "merged-range", originMain: mainTip, head: octopus, moves: asks},
		{name: "a merge group entry that is the move with an unrelated edit", mode: "merged-range", originMain: mainTip, head: mixed, moves: asks, problem: "README.md"},
		{name: "a merge group entry that edits a map main has merged", mode: "merged-range", originMain: move, head: editsMerged, problem: registry + "/manifest.json"},
		{name: "a merge group entry that adds a malformed map", mode: "merged-range", originMain: mainTip, head: malformed, refusal: "bad-move-map"},
		{name: "a pull request whose branch commits its map before the move", mode: "head", originMain: mainTip, head: branch, moves: asks},
		{name: "a local run on that branch", originMain: mainTip, head: branch, moves: asks},
		{name: "a pull request whose branch adds an unrelated commit after its move", mode: "head", originMain: mainTip, head: unrelated, moves: asks, problem: "README.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkout := t.TempDir()
			testrepo.Git(t, dir, "clone", "--quiet", "--shared", "--no-checkout", dir, checkout)
			originMain := tc.originMain
			if tc.mode != "" {
				originMain = malformed
			}
			testrepo.Git(t, checkout, "update-ref", "refs/remotes/origin/main", originMain)
			testrepo.Git(t, checkout, "checkout", "-q", "--detach", tc.head)
			report, err := registryReport(ctx, checkout, tc.mode, tc.mode != "", tc.originMain, tc.head)
			matchDeclared(t, projector, checkout, tc.mode, tc.originMain, tc.head, report, err)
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
			if tc.problem != "" {
				want := max(tc.problems, 1)
				if len(report.Problems) != want || !slices.ContainsFunc(report.Problems, func(err error) bool {
					return strings.Contains(err.Error(), tc.problem)
				}) {
					t.Fatalf("registryReport found problems %v; want %d including %s", report.Problems, want, tc.problem)
				}
			}
		})
	}
}

func TestRegistryReportPreservesRangeHistoryAndReadFailures(t *testing.T) {
	t.Parallel()
	projector := fixtureProjector(t)
	ctx := testrepo.Context(context.Background())
	dir := testrepo.Init(t, map[string]string{"README.md": "base\n"})
	mainTip := testrepo.Git(t, dir, "rev-parse", "HEAD")
	side := testrepo.Commit(t, dir, map[string]string{"README.md": "side\n"}, nil, "a side commit")
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	head, err := r.CommitTree(ctx, nil, mainTip+"^{tree}", []string{mainTip, side}, "a merge\n")
	if err != nil {
		t.Fatal(err)
	}
	testrepo.Git(t, dir, "checkout", "-q", "--detach", head)
	_, err = registryReport(ctx, dir, "merged-range", true, side, head)
	var refusal *refuse.Refusal
	if !errors.As(err, &refusal) || refusal.Kind != "base-not-first-parent" {
		t.Fatalf("registryReport with a second-parent base = %v; want base-not-first-parent", err)
	}
	if _, err := projectFixture(t, projector, dir, "merged-range", side, head); err == nil || !strings.Contains(err.Error(), "not on the first-parent history") {
		t.Fatalf("projector with a second-parent base = %v; want a first-parent error", err)
	}

	const missing = "0123456789abcdef0123456789abcdef01234567"
	for _, mode := range []string{"head", "merged-range"} {
		if _, err := registryReport(ctx, dir, mode, true, missing, head); err == nil || !strings.Contains(err.Error(), missing) {
			t.Fatalf("registryReport of a %s range from a base the checkout lacks = %v; want a read failure naming %s", mode, err, missing)
		}
		if _, err := projectFixture(t, projector, dir, mode, missing, head); err == nil || !strings.Contains(err.Error(), missing) {
			t.Fatalf("projector with a missing base = %v; want an error naming %s", err, missing)
		}
	}
	testrepo.Git(t, dir, "checkout", "-q", "--detach", mainTip)
	other := testrepo.Commit(t, dir, map[string]string{"README.md": "other\n"}, nil, "a different side commit")
	left, err := r.CommitTree(ctx, nil, side+"^{tree}", []string{side, other}, "merge right into left\n")
	if err != nil {
		t.Fatal(err)
	}
	right, err := r.CommitTree(ctx, nil, other+"^{tree}", []string{other, side}, "merge left into right\n")
	if err != nil {
		t.Fatal(err)
	}
	bases, err := r.MergeBases(ctx, left, right)
	slices.Sort(bases)
	want := []string{side, other}
	slices.Sort(want)
	if err != nil || !slices.Equal(bases, want) {
		t.Fatalf("criss-cross fixture has merge bases %v, %v; want %v", bases, err, want)
	}
	testrepo.Git(t, dir, "checkout", "-q", "--detach", left)
	if _, err := projectFixture(t, projector, dir, "head", right, left); err == nil ||
		!strings.Contains(err.Error(), side) || !strings.Contains(err.Error(), other) {
		t.Fatalf("selector with two merge bases = %v; want both bases in the error", err)
	}
}

func TestRegistryReportRefusesARangeItCannotHoldTheCheckoutTo(t *testing.T) {
	t.Parallel()
	projector := fixtureProjector(t)
	ctx := testrepo.Context(context.Background())
	dir := testrepo.Init(t, map[string]string{"README.md": "base\n"})
	mainTip := testrepo.Git(t, dir, "rev-parse", "HEAD")
	head := testrepo.Commit(t, dir, map[string]string{"README.md": "head\n"}, nil, "a commit")
	for _, tc := range []struct{ mode, base, head, names string }{
		{"merged-range", "", head, "the range needs REGISTRY_HEAD_SHA"},
		{"merged-range", "", head, "REGISTRY_BASE_SHA=$(git merge-base HEAD origin/main)"},
		{"head", mainTip, "", "REGISTRY_HEAD_SHA"},
		{"first-parent", mainTip, head, `REGISTRY_MODE is "first-parent"`},
		{"head", mainTip, mainTip, "the checkout's head is " + head},
	} {
		if report, err := registryReport(ctx, dir, tc.mode, true, tc.base, tc.head); err == nil || !strings.Contains(err.Error(), tc.names) {
			t.Errorf("registryReport of mode %q, base %q and head %q = %+v, %v; want a failure naming %s", tc.mode, tc.base, tc.head, report, err, tc.names)
		}
	}
	if _, err := projectFixture(t, projector, dir, "head", mainTip, mainTip); err == nil || !strings.Contains(err.Error(), "the checkout's head is "+head) {
		t.Fatalf("projector with a mismatched head = %v; want an error naming %s", err, head)
	}
}

func fixtureProjector(t *testing.T) string {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" {
		return runfile(t, "LEGION_REGISTRY_PROJECTOR")
	}
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	bin := filepath.Join(t.TempDir(), "registryinputs"+exe)
	cmd := exec.CommandContext(t.Context(), filepath.Join(runtime.GOROOT(), "bin", "go"+exe), "build", "-o", bin, "../internal/registryinputs")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the projector: %v\n%s", err, out)
	}
	return bin
}

func projectFixture(t *testing.T, projector, dir, mode, base, head string) (check.Report, error) {
	t.Helper()
	if mode == "" {
		mode = "head"
	}
	out, err := projectInputs(t, projector, dir, mode, base, head)
	if err != nil {
		return check.Report{}, err
	}
	return compareProjected(t, out, mode)
}

func projectInputs(t *testing.T, projector, dir, mode, base, head string) (string, error) {
	t.Helper()
	out := t.TempDir()
	cmd := exec.CommandContext(t.Context(), projector, dir, out)
	cmd.Dir = dir
	cmd.Env = append(slices.DeleteFunc(testrepo.Env(cmd.Environ()), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		switch name {
		case "CI_COMPARISON_KIND", "LEGION_BASE_SHA", "REGISTRY_MODE", "REGISTRY_HEAD_SHA":
			return true
		}
		return false
	}), "LEGION_BASE_SHA="+base, "REGISTRY_MODE="+mode, "REGISTRY_HEAD_SHA="+head)
	if log, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("read registry comparison: %w: %s", err, log)
	}
	return out, nil
}

func compareProjected(t *testing.T, out, mode string) (check.Report, error) {
	t.Helper()
	return compareProjectedTarget(t, out, mode, "")
}

func compareProjectedTarget(t *testing.T, out, mode, target string) (check.Report, error) {
	t.Helper()
	repo, entries := projectedComparison(t, out, mode)
	return compareDeclared(testrepo.Context(t.Context()), repo, entries, target)
}

func fixtureRegistryTarget(t *testing.T, assigned string) string {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") == "" {
		return assigned
	}
	target := strings.TrimLeft(os.Getenv("TEST_TARGET"), "@")
	if target != assigned {
		t.Fatalf("Bazel fixture runs as %q (TEST_TARGET), want %s", target, assigned)
	}
	return target
}

func compareProjectedTargets(t *testing.T, out, mode, target string) (check.Report, error) {
	t.Helper()
	repo, entries := projectedComparison(t, out, mode)
	ctx := testrepo.Context(t.Context())
	report, err := compareDeclared(ctx, repo, entries, target)
	t.Logf("%s selected registry maps %v", target, report.Moves)
	for _, other := range registryTargets {
		if other == target {
			continue
		}
		filtered, filterErr := compareDeclared(ctx, repo, entries, other)
		t.Logf("%s selected registry maps %v", other, filtered.Moves)
		if filterErr != nil || len(filtered.Problems) != 0 || len(filtered.Moves) != 0 {
			t.Fatalf("declared comparison under %s = %+v, %v; want no selected maps or problems", other, filtered, filterErr)
		}
	}
	return report, err
}

func projectedComparison(t *testing.T, out, mode string) (*gitx.Repo, []comparison) {
	t.Helper()
	data := readDeclared(t, filepath.Join(out, "comparison.json"))
	if data.State != "base" || data.Mode != mode || data.Entries == nil {
		t.Fatalf("selector returned state %q and mode %q, want a %s comparison", data.State, data.Mode, mode)
	}
	var repo *gitx.Repo
	if data.ObjectFormat != "" {
		repo = loadTrees(t, filepath.Join(out, "trees.pack"), data.ObjectFormat)
	}
	return repo, data.Entries
}

func matchDeclared(t *testing.T, projector, dir, mode, base, head string, native check.Report, nativeErr error) {
	t.Helper()
	got, err := projectFixture(t, projector, dir, mode, base, head)
	if nativeErr != nil || err != nil {
		var wantRefusal, gotRefusal *refuse.Refusal
		if !errors.As(nativeErr, &wantRefusal) || !errors.As(err, &gotRefusal) || wantRefusal.Kind != gotRefusal.Kind {
			t.Fatalf("declared comparison error = %v; native = %v", err, nativeErr)
		}
		return
	}
	if !slices.Equal(got.Moves, native.Moves) || len(got.Problems) != len(native.Problems) {
		t.Fatalf("declared moves %v and problems %v; native moves %v and problems %v",
			got.Moves, got.Problems, native.Moves, native.Problems)
	}
	for i, want := range native.Problems {
		actual := got.Problems[i]
		var mismatch, declaredMismatch *check.RegenerationMismatch
		if errors.As(want, &mismatch) && errors.As(actual, &declaredMismatch) {
			_, wantPaths, _ := strings.Cut(mismatch.Error(), ":\n")
			_, gotPaths, _ := strings.Cut(declaredMismatch.Error(), ":\n")
			if wantPaths != "" && gotPaths == wantPaths {
				continue
			}
		} else if actual.Error() == want.Error() {
			continue
		}
		t.Errorf("declared problem %d = %v; native = %v", i+1, actual, want)
	}
}

func childTest(t *testing.T, run string, env ...string) (string, error) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run="+run, "-test.v", "-test.count=1")
	inputs := []string{"CI_COMPARISON_KIND=", "REGISTRY_MODE=", "REGISTRY_BASE_SHA=", "REGISTRY_HEAD_SHA=", "TEST_SRCDIR=", "TEST_TARGET=", "GO_TEST_RUN_FROM_BAZEL="}
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(variable string) bool {
		return slices.ContainsFunc(inputs, func(input string) bool { return strings.HasPrefix(variable, input) })
	}), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestDeclaredRegistryFixtureExecutionModes(t *testing.T) {
	const ordinary = "TestDeclaredRegistryReadsPatchesBaseFromThePack"
	const formatter = "TestDeclaredRegistryRegeneratesABazelFormatMapOnTheHeadsModuleGraph"
	srcdir := os.Getenv("TEST_SRCDIR")
	bazel := t.TempDir()
	type fixtureCase struct {
		name, test, srcdir, target, result, reason string
	}
	cases := []fixtureCase{
		{"direct without a target", formatter, "", "", "SKIP", "the sealed Bazel, buildozer and buildifier"},
		{"direct with an unrelated target", formatter, "", "not_a_registry_target", "SKIP", "the sealed Bazel, buildozer and buildifier"},
		{"Bazel without a target", ordinary, bazel, "", "FAIL", "TEST_TARGET"},
		{"Bazel with an unknown target", ordinary, bazel, "not_a_registry_target", "FAIL", "TEST_TARGET"},
		{"Bazel with another fixture's target", ordinary, bazel, registryFoldTarget, "FAIL", "TEST_TARGET"},
	}
	want := registryTestTarget + " selected registry maps [" + asksMoveID + "]"
	if srcdir == "" {
		cases = append(cases, fixtureCase{"direct ordinary without a target", ordinary, "", "", "PASS", want})
	} else {
		cases = append(cases,
			fixtureCase{"assigned Bazel target", ordinary, srcdir, registryTestTarget, "PASS", want},
			fixtureCase{"repository-prefixed Bazel target", ordinary, srcdir, "@@" + registryTestTarget, "PASS", want})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := childTest(t, "^"+tc.test+"$", "TEST_SRCDIR="+tc.srcdir, "TEST_TARGET="+tc.target)
			if (err != nil) != (tc.result == "FAIL") || !strings.Contains(out, "--- "+tc.result+": "+tc.test+" ") || !strings.Contains(out, tc.reason) {
				t.Fatalf("fixture with TEST_SRCDIR=%q and TEST_TARGET=%q = %v; want %s naming %q:\n%s", tc.srcdir, tc.target, err, tc.result, tc.reason, out)
			}
			if tc.result == "FAIL" && (!strings.Contains(out, fmt.Sprintf("%q", tc.target)) || !strings.Contains(out, registryTestTarget)) {
				t.Fatalf("fixture failure must name the actual target %q and assigned target %s:\n%s", tc.target, registryTestTarget, out)
			}
		})
	}
}

func TestDeclaredRegistryRequiresABaseOrAnExplicitNoBase(t *testing.T) {
	for _, tc := range []struct {
		state, contents, result, reason string
	}{
		{"none", `{"state": "none"}`, "SKIP", "this run has no base"},
		{"unset", `{"state": "unset"}`, "FAIL", "Bazel registry test requires LEGION_BASE_SHA"},
		{"unreadable", "", "FAIL", "comparison.json:"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			dir := t.TempDir()
			if tc.contents != "" {
				if err := os.WriteFile(filepath.Join(dir, "comparison.json"), []byte(tc.contents), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out, err := childTest(t, "^TestRegistryMoves$", "TEST_SRCDIR="+dir, "LEGION_REGISTRY_COMPARISON=comparison.json")
			if (err != nil) != (tc.result == "FAIL") || !strings.Contains(out, "--- "+tc.result+": TestRegistryMoves ") || !strings.Contains(out, tc.reason) {
				t.Fatalf("declared comparison %s = %v, want %s naming %q:\n%s", tc.state, err, tc.result, tc.reason, out)
			}
		})
	}
}
