// Package registry holds one directory per structural move, tools/moves/registry/<id>/, with the
// move's map in manifest.json. Its test is each move pull request's own map test.
package registry_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

// main is the branch a local run checks against: main as the remote has it.
const main = "origin/main"

// TestRegistryMoves checks the declared Bazel comparison. CI selects head or merged-range
// with REGISTRY_MODE and names the endpoints in REGISTRY_HEAD_SHA and LEGION_BASE_SHA.
// Head checks new maps against the merge base and rejects edits to merged maps. Merged-range
// checks each registry-changing commit on the first-parent line against its first parent.
// Native go test checks the checkout against origin/main (registryReport).
// CI_COMPARISON_KIND=none skips only this comparison, not the scratch repository tests.
func TestRegistryMoves(t *testing.T) {
	if os.Getenv("TEST_SRCDIR") != "" {
		checkDeclared(t)
		return
	}
	if comparison, set := os.LookupEnv("CI_COMPARISON_KIND"); set {
		if comparison != "none" {
			t.Fatalf("CI_COMPARISON_KIND is %q: a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND", comparison)
		}
		t.Skipf("this run has no base (CI_COMPARISON_KIND=none): no registry map is checked against a base, and %s is not read in its place", main)
	}
	ctx := context.Background()
	report, err := registryReport(ctx)
	if err != nil {
		failRegistry(t, err)
	}
	for _, problem := range report.Problems {
		t.Error(problem)
	}
	t.Logf("checked registry maps [%s] at %s against %s", strings.Join(report.Moves, " "), report.Head, report.Base)
}

// registryReport checks the live checkout for native Go runs. With no registry mode it uses
// origin/main. Report fixtures can name a mode and both endpoints explicitly.
func registryReport(ctx context.Context) (check.Report, error) {
	mode, named := os.LookupEnv("REGISTRY_MODE")
	if !named {
		return check.Head(ctx, ".", main)
	}
	base, head := os.Getenv("REGISTRY_BASE_SHA"), os.Getenv("REGISTRY_HEAD_SHA")
	if base == "" || head == "" {
		return check.Report{}, fmt.Errorf("REGISTRY_MODE is %q and the range needs REGISTRY_HEAD_SHA (%q) and REGISTRY_BASE_SHA (%q): "+
			"for a native run, set REGISTRY_BASE_SHA=$(git merge-base HEAD origin/main) beside the other two, or set none of the three", mode, head, base)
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

func failRegistry(t *testing.T, err error) {
	t.Helper()
	var formatted strings.Builder
	refuse.Print(&formatted, err)
	t.Fatal(strings.TrimSuffix(formatted.String(), "\n"))
}
