package registry_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/check"
	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/refuse"
)

const main = "origin/main"

func TestRegistryMoves(t *testing.T) {
	if out := os.Getenv("LEGION_REGISTRY_FORMAT_REPORT_OUT"); out != "" {
		writeFormatReport(t, out)
		return
	}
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
	mode, named := os.LookupEnv("REGISTRY_MODE")
	report, err := registryReport(ctx, ".", mode, named, os.Getenv("REGISTRY_BASE_SHA"), os.Getenv("REGISTRY_HEAD_SHA"))
	if err != nil {
		failRegistry(t, err)
	}
	for _, problem := range report.Problems {
		t.Error(problem)
	}
	t.Logf("checked registry maps [%s] at %s against %s", strings.Join(report.Moves, " "), report.Head, report.Base)
}

func registryReport(ctx context.Context, dir, mode string, named bool, base, head string) (check.Report, error) {
	if !named {
		return check.Head(ctx, dir, main)
	}
	if base == "" || head == "" {
		return check.Report{}, fmt.Errorf("REGISTRY_MODE is %q and the range needs REGISTRY_HEAD_SHA (%q) and REGISTRY_BASE_SHA (%q): "+
			"for a native run, set REGISTRY_BASE_SHA=$(git merge-base HEAD origin/main) beside the other two, or set none of the three", mode, head, base)
	}
	switch mode {
	case "head":
		report, err := check.Head(ctx, dir, base)
		if err == nil && report.Head != head {
			return check.Report{}, fmt.Errorf("the checkout's head is %s, and the run names REGISTRY_HEAD_SHA %s", report.Head, head)
		}
		return report, err
	case "merged-range":
		r, err := gitx.Open(ctx, dir)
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
