// Package registry holds one directory per structural move, tools/moves/registry/<id>/, with the
// move's map in manifest.json. Its test is each move pull request's own map test.
package registry_test

import (
	"context"
	"fmt"
	"os"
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
// no map the base has merged; merged-range (a merge group, the merge bot's staging push, a manual
// main run) checks each registry-changing commit on the head's first-parent line after the base
// against its own first parent, and a merge there that integrates several pull requests at once
// one pull request at a time. A local run, which names no mode, checks the checked-out head
// against origin/main as head does. Either mode fails where it cannot read its history; it never
// passes having checked nothing.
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
	base, head := os.Getenv("REGISTRY_BASE_SHA"), os.Getenv("REGISTRY_HEAD_SHA")
	if base == "" || head == "" {
		return check.Report{}, fmt.Errorf("REGISTRY_MODE is %q and the range needs REGISTRY_HEAD_SHA (%q) and REGISTRY_BASE_SHA (%q): "+
			"in CI, .github/scripts/ci-leg.sh sets both from the selection; "+
			"in a local run, set REGISTRY_BASE_SHA=$(git merge-base HEAD origin/main) beside the other two, or set none of the three", mode, head, base)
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

// TestMain runs the tests in the checkout's directory of this package, whose history
// TestRegistryMoves reads: the working directory under go test, and under Bazel, which runs the
// test in its runfiles tree of links to the target's files, the directory this file's link
// resolves to (the target runs outside the sandbox, so that is the checkout). A test that reads
// another repository's history changes into it itself (report_test.go).
func TestMain(m *testing.M) {
	testcheckout.Main(m, "registry_test.go")
}
