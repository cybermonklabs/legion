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

const main = "origin/main"

// TestRegistryMoves checks each move against the base named by CI, or origin/main in a local run.
func TestRegistryMoves(t *testing.T) {
	report, err := registryReport(t.Context())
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

// registryReport reads HEAD from the checkout, and only the base and comparison kind from CI.
func registryReport(ctx context.Context) (check.Report, error) {
	base, kind := os.Getenv("LEGION_BASE_SHA"), os.Getenv("LEGION_BASE_KIND")
	required := os.Getenv("LEGION_BASE_REQUIRED") == "1"
	if base == "" {
		if required || kind != "" {
			return check.Report{}, fmt.Errorf("LEGION_BASE_SHA is required for comparison kind %q", kind)
		}
		return check.Head(ctx, ".", main)
	}
	switch kind {
	case "pull-request":
		return check.Head(ctx, ".", base)
	case "":
		if required {
			return check.Report{}, fmt.Errorf("LEGION_BASE_KIND is required in CI")
		}
		return check.Head(ctx, ".", base)
	case "merged-range":
		r, err := gitx.Open(ctx, ".")
		if err != nil {
			return check.Report{}, err
		}
		return check.MergedRange(ctx, r, "HEAD", base)
	default:
		return check.Report{}, fmt.Errorf("unknown LEGION_BASE_KIND %q: use pull-request or merged-range", kind)
	}
}

// TestMain puts the test in the checkout so it can read Git history outside the sandbox.
func TestMain(m *testing.M) {
	testcheckout.Main(m, "registry_test.go")
}
