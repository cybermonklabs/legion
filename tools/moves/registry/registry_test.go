// Package registry holds one directory per structural move, tools/moves/registry/<id>/, with the
// move's map in manifest.json. Its test is each move pull request's own map test.
package registry_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/internal/testcheckout"
	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

// main is the branch a local run checks against: main as the remote has it.
const main = "origin/main"

// TestRegistryMoves holds the head to its moves. A run CI names gives its mode and its range:
// REGISTRY_MODE head checks each registry directory REGISTRY_HEAD_SHA adds over its merge base
// with REGISTRY_BASE_SHA, which must be its map applied to that merge base, and that the head edits
// no map the base has merged; merged-range (a merge group, a manual main run) checks each
// registry-changing commit on the head's first-parent line after the base against its own first
// parent. A local run, which names no mode, checks the checked-out head against origin/main as
// head does. Either mode fails where it cannot read its history; it never passes having checked
// nothing.
//
// With the no-base fact CI_COMPARISON_KIND=none there is no base to hold a map
// to: the test skips, naming the missing base, whatever range the environment names. The other
// tests of this package read their own fixtures' histories and run as ever.
func TestRegistryMoves(t *testing.T) {
	if comparison, set := os.LookupEnv("CI_COMPARISON_KIND"); set {
		if comparison != "none" {
			t.Fatalf("CI_COMPARISON_KIND is %q: a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND", comparison)
		}
		t.Skipf("this run has no base (CI_COMPARISON_KIND=none): no registry map is checked against a base, and %s is not read in its place", main)
	}
	ctx := context.Background()
	report, err := registryReport(ctx)
	if err != nil {
		var formatted strings.Builder
		refuse.Print(&formatted, err)
		t.Fatal(strings.TrimSuffix(formatted.String(), "\n"))
	}
	for _, problem := range report.Problems {
		t.Error(problem)
	}
	t.Logf("checked registry maps [%s] at %s against %s", strings.Join(report.Moves, " "), report.Head, report.Base)
}

// registryReport checks the range the run names (TestRegistryMoves says how), and fails a range it
// cannot hold the checkout to: a mode with no base or head, a mode the check has not, or, in head
// mode, which reads the checkout's head, a head that is not the one the run names. In CI, the
// leg's history step puts the selected base in the checkout, and ci-leg.sh validates it there.
func registryReport(ctx context.Context) (check.Report, error) {
	mode, named := os.LookupEnv("REGISTRY_MODE")
	if !named {
		return check.Head(ctx, ".", main)
	}
	base, err := rangeValue("REGISTRY_BASE_SHA")
	if err != nil {
		return check.Report{}, err
	}
	head, err := rangeValue("REGISTRY_HEAD_SHA")
	if err != nil {
		return check.Report{}, err
	}
	if base == "" || head == "" {
		return check.Report{}, fmt.Errorf("REGISTRY_MODE is %q and the range needs REGISTRY_HEAD_SHA (%q) and REGISTRY_BASE_SHA (%q): "+
			"in CI, .github/scripts/ci-leg.sh writes both to the file LEGION_CHANGE_RANGE_FILE names; "+
			"in a local run, pass REGISTRY_BASE_SHA=$(git merge-base HEAD origin/main) beside the other two with --test_env, or set none of the three", mode, head, base)
	}
	switch mode {
	case "head":
		report, err := check.Head(ctx, ".", base)
		if err == nil && report.Head != head {
			return check.Report{}, fmt.Errorf("the checkout's head is %s, and the run names REGISTRY_HEAD_SHA %s", report.Head, head)
		}
		return report, err
	case "merged-range":
		r, err := gitx.Open(ctx, ".")
		if err != nil {
			return check.Report{}, err
		}
		return check.MergedRange(ctx, r, head, base)
	default:
		return check.Report{}, fmt.Errorf("REGISTRY_MODE is %q: a run names head or merged-range", mode)
	}
}

// rangeValue reads one commit of the run's range: from the change-range file that
// .github/scripts/ci-leg.sh writes and LEGION_CHANGE_RANGE_FILE names, or, in a local run without
// that file, from the test's environment (--test_env). The commits change on every run, so CI keeps
// them out of the environment, which is in this test's action key, and the file is read only when
// the test runs. A run names its range by the file or by its environment, never both: a value in
// the environment beside the file fails, so a --test_env value cannot reach CI, whose every leg
// passes the file.
func rangeValue(name string) (string, error) {
	value, set := os.LookupEnv(name)
	file := os.Getenv("LEGION_CHANGE_RANGE_FILE")
	if file == "" {
		return value, nil
	}
	if set {
		return "", fmt.Errorf("the environment holds %s beside the change-range file %s: a run names its range by the file or by its environment, never both, and CI names it by the file", name, file)
	}
	content, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("LEGION_CHANGE_RANGE_FILE names %s, which cannot be read: %w", file, err)
	}
	for _, line := range strings.Split(string(content), "\n") {
		if value, found := strings.CutPrefix(line, name+"="); found {
			return value, nil
		}
	}
	return "", nil
}

// TestRangeValueReadsTheFileOrTheEnvironment: with the change-range file, each commit comes from
// it; without it, from the environment; a commit in the environment beside the file fails, and so
// does a file that cannot be read, rather than reading as no range.
func TestRangeValueReadsTheFileOrTheEnvironment(t *testing.T) {
	file := filepath.Join(t.TempDir(), "change-range.env")
	if err := os.WriteFile(file, []byte("REGISTRY_HEAD_SHA=head\nLEGION_BASE_SHA=base\nREGISTRY_BASE_SHA=base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setRange(t, "", "", "")
	t.Setenv("LEGION_CHANGE_RANGE_FILE", file)
	for name, want := range map[string]string{"REGISTRY_HEAD_SHA": "head", "REGISTRY_BASE_SHA": "base"} {
		if got, err := rangeValue(name); err != nil || got != want {
			t.Errorf("rangeValue(%s) over the file = %q, %v; want %q", name, got, err, want)
		}
	}
	t.Setenv("REGISTRY_HEAD_SHA", "fromenv")
	if got, err := rangeValue("REGISTRY_HEAD_SHA"); err == nil || !strings.Contains(err.Error(), "the environment holds REGISTRY_HEAD_SHA beside the change-range file") {
		t.Errorf("rangeValue with the file and the environment = %q, %v; want the refusal of both", got, err)
	}
	t.Setenv("LEGION_CHANGE_RANGE_FILE", "")
	if got, err := rangeValue("REGISTRY_HEAD_SHA"); err != nil || got != "fromenv" {
		t.Errorf("rangeValue without the file = %q, %v; want the environment's %q", got, err, "fromenv")
	}
	t.Setenv("LEGION_CHANGE_RANGE_FILE", filepath.Join(t.TempDir(), "missing.env"))
	if got, err := rangeValue("REGISTRY_BASE_SHA"); err == nil {
		t.Errorf("rangeValue over a missing file = %q, nil; want an error naming the file", got)
	}
}

// TestMain runs the tests in the checkout's directory of this package, whose history
// TestRegistryMoves reads: the working directory under go test, and under Bazel, which runs the
// test in its runfiles tree of links to the target's files, the directory this file's link
// resolves to (the target runs outside the sandbox, so that is the checkout). A test that reads
// another repository's history changes into it itself (report_test.go).
func TestMain(m *testing.M) {
	testcheckout.Main(m, "registry_test.go")
}
