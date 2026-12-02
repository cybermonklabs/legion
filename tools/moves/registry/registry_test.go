// Package registry holds one directory per structural move, tools/moves/registry/<id>/, with the
// move's map in manifest.json. Its test is each move pull request's own map test.
package registry_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
)

// main is the branch every move is checked against: main as the remote has it.
const main = "origin/main"

// TestRegistryMoves holds the head of the checkout this test runs in (git's HEAD, or jj's @-) to
// its moves: each registry directory the head adds over its merge base with origin/main must be
// its map applied to that merge base, and the head may edit no map origin/main has merged. Where
// it cannot read the head, origin/main or the merge base, it fails and names what it could not
// read; it never passes having checked nothing.
func TestRegistryMoves(t *testing.T) {
	ctx := context.Background()
	report, err := registryReport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range report.Problems {
		t.Error(problem)
	}
	t.Logf("checked registry maps [%s] at %s against %s", strings.Join(report.Moves, " "), report.Head, report.Base)
}

func registryReport(ctx context.Context) (check.Report, error) {
	if os.Getenv("GITHUB_EVENT_NAME") == "workflow_dispatch" && os.Getenv("GITHUB_REF") == "refs/heads/main" {
		r, err := gitx.Open(ctx, ".")
		if err != nil {
			return check.Report{}, err
		}
		return check.MergedRange(ctx, r, "HEAD", main)
	}
	return check.Head(ctx, ".", main)
}
