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

	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

// main is the branch every move is checked against: main as the remote has it.
const main = "origin/main"

// TestRegistryMoves uses the checked-out head in ordinary pull-request and local runs: each
// registry directory the head adds over its merge base with origin/main must be its map applied
// to that merge base, and the head may edit no map origin/main has merged. A merge group and a
// manual main run instead check each registry-changing commit on HEAD's first-parent line after
// origin/main against its own first parent. Either mode fails where it cannot read its history;
// it never passes having checked nothing.
func TestRegistryMoves(t *testing.T) {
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

// registryReport selects the head mode for ordinary runs and the committed-range mode for a merge
// group, which lands each pull request as one squashed commit after origin/main, and for a manual
// dispatch on main, whose range can hold several registry commits. In both, the text-checks job
// has pointed origin/main at the commit the run lands onto: main's commit under the group, or the
// manual run's migration-base.
func registryReport(ctx context.Context) (check.Report, error) {
	event := os.Getenv("GITHUB_EVENT_NAME")
	if event == "merge_group" || (event == "workflow_dispatch" && os.Getenv("GITHUB_REF") == "refs/heads/main") {
		r, err := gitx.Open(ctx, ".")
		if err != nil {
			return check.Report{}, err
		}
		return check.MergedRange(ctx, r, "HEAD", main)
	}
	return check.Head(ctx, ".", main)
}

// TestMain runs the tests in the checkout's directory of this package, whose history
// TestRegistryMoves reads: the working directory under go test, and under Bazel, which runs the
// test in its runfiles tree of links to the target's files, the directory this file's link
// resolves to (the target runs outside the sandbox, so that is the checkout). A test that reads
// another repository's history changes into it itself (report_test.go).
func TestMain(m *testing.M) {
	self, err := filepath.EvalSymlinks("registry_test.go")
	if err == nil {
		err = os.Chdir(filepath.Dir(self))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "run in the checkout's directory of the package:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
