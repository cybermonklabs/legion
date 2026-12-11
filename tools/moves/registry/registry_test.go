// Package registry holds one directory per structural move, tools/moves/registry/<id>/, with the
// move's map in manifest.json. Its test is each move pull request's own map test.
package registry_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/internal/testcheckout"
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

// TestMain materializes Bazel's declared Git objects in a writable scratch repository.
// Plain go test keeps the checkout path. report_test.go changes into its own repositories.
func TestMain(m *testing.M) {
	facts := os.Getenv("LEGION_HISTORY_FACTS")
	if facts == "" {
		testcheckout.Main(m, "registry_test.go")
	}
	os.Exit(historyMain(m, facts))
}

func historyMain(m *testing.M, facts string) int {
	runfile := func(path string) string {
		if filepath.IsAbs(path) {
			return path
		}
		return filepath.Join(os.Getenv("TEST_SRCDIR"), path)
	}
	temporary := os.Getenv("TEST_TMPDIR")
	if temporary == "" {
		fmt.Fprintln(os.Stderr, "registry history: TEST_TMPDIR is not set")
		return 1
	}
	dir, err := os.MkdirTemp(temporary, "registry-history-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "registry history:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	// The shared materializer strips inherited GIT_* variables before every Git child.
	cmd := exec.Command("python3", runfile(os.Getenv("LEGION_HISTORY_MATERIALIZER")), runfile(facts), dir)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "registry history: %v\n%s", err, out)
		return 1
	}
	if err := os.Chdir(dir); err != nil {
		fmt.Fprintln(os.Stderr, "registry history:", err)
		return 1
	}
	return m.Run()
}
