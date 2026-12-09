// Package registry holds one directory per structural move, tools/moves/registry/<id>/, with the
// move's map in manifest.json. Its test is each move pull request's own map test.
package registry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/internal/testcheckout"
	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// main is the branch every move is checked against: main as the remote has it.
const main = "origin/main"

// TestRegistryMoves uses the checked-out head in ordinary pull-request, branch and local runs:
// each registry directory the head adds over the base must be its map applied to that base, and
// the head may edit no map the base holds. A merge group and a dispatch of main instead check each
// registry-changing commit on HEAD's first-parent line after the base against its own first
// parent, so an unrelated entry of another pull request is in no move's comparison. Either mode
// fails where it cannot read its history; it never passes having checked nothing.
//
// With CI_COMPARISON_KIND=none, the explicit no-base fact of a local plan with no base, which the
// registry's configuration passes in place of CI_BASE_SHA, there is no base to hold a map to: the
// test skips, naming the missing base, and reads neither origin/main nor any history. The other
// tests of this package read their own fixtures' histories and run as ever. CI_COMPARISON_KIND of
// another value, or beside CI_BASE_SHA, fails the test.
func TestRegistryMoves(t *testing.T) {
	if comparison, set := os.LookupEnv("CI_COMPARISON_KIND"); set {
		if _, keyed := os.LookupEnv("CI_BASE_SHA"); comparison != "none" || keyed {
			t.Fatalf("CI_COMPARISON_KIND is %q, and CI_BASE_SHA is set: %t; a plan with no base passes none and no CI_BASE_SHA", comparison, keyed)
		}
		t.Skip("this run has no base (CI_COMPARISON_KIND=none): no registry map is checked against a base, and origin/main is not read in its place")
	}
	ctx := context.Background()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	report, err := registryReport(ctx, dir)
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

// registryReport reads only the declared base, mode and head in CI. The changes job chooses
// merged-range for a merge group, which lands each pull request as one squashed commit after the
// base, and for a dispatch of main, whose range can hold several registry commits, and head
// otherwise, without putting an event, ref or event file in this target. Local runs keep Head
// against main. dir is the absolute path of this package's directory in the checkout it reads:
// the base helper runs from the root three directories above it.
func registryReport(ctx context.Context, dir string) (check.Report, error) {
	base, keyed := os.LookupEnv("CI_BASE_SHA")
	mode := os.Getenv("REGISTRY_MODE")
	head := os.Getenv("REGISTRY_HEAD_SHA")
	if !keyed {
		base, mode = main, "head"
	}
	if mode != "head" && mode != "merged-range" {
		return check.Report{}, fmt.Errorf("REGISTRY_MODE is %q, neither head nor merged-range", mode)
	}
	var r *gitx.Repo
	var report check.Report
	var err error
	if keyed {
		r, err = gitx.Open(ctx, dir)
		if err != nil {
			return report, err
		}
		actual, err := r.Commit(ctx, "HEAD")
		if err != nil {
			return report, err
		}
		if head != actual {
			return report, fmt.Errorf("REGISTRY_HEAD_SHA is %q, not the checked head %s", head, actual)
		}
		root := filepath.Clean(filepath.Join(dir, "..", "..", ".."))
		cmd := exec.CommandContext(ctx, filepath.Join(root, ".github/scripts/edited-migrations-base.sh"), "--require-ancestor")
		cmd.Dir = root
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return report, fmt.Errorf("read CI_BASE_SHA with edited-migrations-base.sh: %w: %s", err, strings.TrimSpace(stderr.String()))
		}
		base = strings.TrimSpace(string(out))
	}
	if mode == "merged-range" {
		return check.MergedRange(ctx, r, head, base)
	}
	report, err = check.Head(ctx, dir, base)
	if err == nil && keyed && report.Head != head {
		return report, fmt.Errorf("REGISTRY_HEAD_SHA is %q, not the checked head %s", head, report.Head)
	}
	return report, err
}

// TestMain runs the tests in the checkout's directory of this package, whose history
// TestRegistryMoves reads: the working directory under go test, and under Bazel, which runs the
// test in its runfiles tree of links to the target's files, the directory this file's link
// resolves to (the target runs outside the sandbox, so that is the checkout). A test that reads
// another repository's history passes registryReport that repository's directory itself
// (report_test.go).
func TestMain(m *testing.M) {
	testcheckout.Main(m, "registry_test.go")
}

// baseHelpers are the scripts the keyed mode of registryReport runs from the repository root.
var baseHelpers = []string{"edited-migrations-base.sh", "fetch-depth-if-shallow.sh"}

// baseHelperRepo makes a repository of files and of this checkout's base helpers under
// .github/scripts, commits the helpers' executable bits, and returns the repository and that
// commit: the shape of a checkout whose tools/moves/registry registryReport reads in keyed mode.
// It reads the helpers from the checkout, three directories above the one TestMain runs in.
func baseHelperRepo(t *testing.T, files map[string]string) (root, base string) {
	t.Helper()
	files = maps.Clone(files)
	for _, name := range baseHelpers {
		path := ".github/scripts/" + name
		body, err := os.ReadFile(filepath.Join("..", "..", "..", path))
		if err != nil {
			t.Fatal(err)
		}
		files[path] = string(body)
	}
	root = testrepo.Init(t, files)
	for _, name := range baseHelpers {
		if err := os.Chmod(filepath.Join(root, ".github/scripts", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root, testrepo.Commit(t, root, nil, nil, "make base helpers executable")
}

// The mode is independent of the base: a move branch can commit its map before its moved files,
// while a main bypass range checks each committed move separately. Events never choose a mode
// inside the target, and a later moving origin/main never replaces the declared base.
func TestRegistryDeclaredInputs(t *testing.T) {
	testrepo.Isolate(t)
	root, base := baseHelperRepo(t, map[string]string{
		"old/file.txt":                     "move this file\n",
		"tools/moves/registry/fixture.txt": "registry fixture\n",
	})
	dir := filepath.Join(root, "tools/moves/registry")
	m := manifest.Manifest{
		ID: "20261206100000-inputs", Kind: manifest.FileRename,
		Sources: []string{"old"}, Destinations: []string{"new"},
		Writes: []string{"old", "new"},
	}
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	testrepo.Commit(t, root, map[string]string{
		manifest.RegistryDir + "/" + m.ID + "/manifest.json": string(body) + "\n",
	}, nil, "the map alone")
	branchHead := testrepo.Commit(t, root, map[string]string{
		"new/file.txt": "move this file\n",
	}, []string{"old/file.txt"}, "apply the map")
	t.Setenv("CI_BASE_SHA", base)
	t.Setenv("REGISTRY_MODE", "head")
	t.Setenv("REGISTRY_HEAD_SHA", branchHead)
	t.Setenv("GITHUB_EVENT_NAME", "workflow_dispatch")
	t.Setenv("GITHUB_REF", "refs/heads/main")
	t.Setenv("GITHUB_EVENT_PATH", filepath.Join(t.TempDir(), "absent-event.json"))
	testrepo.Git(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
	report, err := registryReport(context.Background(), dir)
	if err != nil || len(report.Problems) != 0 || len(report.Moves) != 1 || report.Base != base {
		t.Fatalf("head mode rejected a two-commit move branch or changed its base: %+v, %v", report, err)
	}
	t.Setenv("REGISTRY_MODE", "merged-range")
	report, err = registryReport(context.Background(), dir)
	if err != nil || len(report.Problems) == 0 {
		t.Fatalf("merged-range did not check the incomplete map-only commit: %+v, %v", report, err)
	}

	r, err := gitx.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	move := testrepo.MoveCommit(t, r, base, m)
	testrepo.Git(t, root, "checkout", "-q", "--detach", move)
	if branchHead == move || testrepo.Git(t, root, "rev-parse", branchHead+"^{tree}") != testrepo.Git(t, root, "rev-parse", move+"^{tree}") {
		t.Fatal("the split and squashed move fixtures must have distinct histories and identical final trees")
	}
	t.Setenv("REGISTRY_HEAD_SHA", move)
	report, err = registryReport(context.Background(), dir)
	if err != nil || len(report.Problems) != 0 || len(report.Moves) != 1 {
		t.Fatalf("the declared squashed head did not get its own passing result: %+v, %v", report, err)
	}
	tip := testrepo.Commit(t, root, map[string]string{"README.md": "an unrelated later commit\n"}, nil, "after the move")
	t.Setenv("GITHUB_EVENT_NAME", "pull_request")
	t.Setenv("REGISTRY_HEAD_SHA", tip)
	report, err = registryReport(context.Background(), dir)
	if err != nil || len(report.Problems) != 0 || len(report.Moves) != 1 || report.Base != base {
		t.Fatalf("merged-range did not preserve the committed move's own parent: %+v, %v", report, err)
	}
	// Head mode, which an ordinary branch takes, compares the whole head with the base, whatever
	// event the job's environment names: the target reads none.
	t.Setenv("REGISTRY_MODE", "head")
	t.Setenv("GITHUB_EVENT_NAME", "merge_group")
	t.Setenv("GITHUB_REF", "refs/heads/gh-readonly-queue/main/pr-2-ahead")
	report, err = registryReport(context.Background(), dir)
	if err != nil || len(report.Problems) != 1 || !strings.Contains(report.Problems[0].Error(), "README.md") {
		t.Fatalf("head mode did not compare the whole head, or an event chose the mode: %+v, %v", report, err)
	}
	t.Logf("head mode: base %s, valid move %s, later unrelated README commit %s: %v", base, move, tip, report.Problems[0])
	t.Setenv("REGISTRY_HEAD_SHA", branchHead)
	if _, err := registryReport(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "REGISTRY_HEAD_SHA") {
		t.Fatalf("a declared head that does not match the read history was not refused: %v", err)
	}
	t.Setenv("REGISTRY_MODE", "not-a-mode")
	if _, err := registryReport(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "REGISTRY_MODE") {
		t.Fatalf("invalid declared mode was not refused: %v", err)
	}
}
