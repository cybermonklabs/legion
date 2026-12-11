// Package registry holds one directory per structural move, tools/moves/registry/<id>/, with the
// move's map in manifest.json. Its test is each move pull request's own map test.
package registry_test

import (
	"context"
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
//
// With the no-base fact CI_COMPARISON_KIND=none
// (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against) there is no base to hold a map
// to: the test skips, naming the missing base, whatever event the environment names. The other
// tests of this package read their own fixtures' histories and run as ever.
func TestRegistryMoves(t *testing.T) {
	if comparison, set := os.LookupEnv("CI_COMPARISON_KIND"); set {
		if comparison != "none" {
			t.Fatalf("CI_COMPARISON_KIND is %q: a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND", comparison)
		}
		t.Skipf("this run has no base (CI_COMPARISON_KIND=none): no registry map is checked against a base, and %s is not read in its place", main)
	}
	ctx := context.Background()
	report, err := registryReport(ctx, historyDir(t))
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
func registryReport(ctx context.Context, dir string) (check.Report, error) {
	event := os.Getenv("GITHUB_EVENT_NAME")
	if event == "merge_group" || (event == "workflow_dispatch" && os.Getenv("GITHUB_REF") == "refs/heads/main") {
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			return check.Report{}, err
		}
		return check.MergedRange(ctx, r, "HEAD", main)
	}
	return check.Head(ctx, dir, main)
}

// historyDir is the checkout TestRegistryMoves reads: under plain go test the checkout's own
// directory of this package, and under Bazel a writable scratch repository holding only the Git
// objects the target declares (LEGION_HISTORY_FACTS, bazel/history/pack.py). The test calls it
// after its no-base gate, so a run with no base runs no git.
func historyDir(t *testing.T) string {
	t.Helper()
	facts := os.Getenv("LEGION_HISTORY_FACTS")
	if facts == "" {
		return "."
	}
	runfile := func(path string) string {
		if filepath.IsAbs(path) {
			return path
		}
		return filepath.Join(os.Getenv("TEST_SRCDIR"), path)
	}
	dir := t.TempDir()
	// The shared materializer strips inherited GIT_* variables before every Git child.
	out, err := exec.Command("python3", runfile(os.Getenv("LEGION_HISTORY_MATERIALIZER")), runfile(facts), dir).CombinedOutput()
	if err != nil {
		t.Fatalf("materializing the declared history: %v\n%s", err, out)
	}
	return dir
}

// TestMain runs the tests in the checkout's directory of this package under plain go test,
// whose history TestRegistryMoves reads. Under Bazel, which runs the test in its runfiles tree,
// the declared history replaces the checkout (historyDir). report_test.go changes into its own
// repositories.
func TestMain(m *testing.M) {
	if os.Getenv("LEGION_HISTORY_FACTS") == "" {
		testcheckout.Main(m, "registry_test.go")
	}
	os.Exit(m.Run())
}
