// Package registry holds one directory per structural move, tools/moves/registry/<id>/, with the
// move's map in manifest.json. Its test is each move pull request's own map test.
package registry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// main is the branch every move is checked against: main as the remote has it.
const main = "origin/main"

// TestRegistryMoves uses the checked-out head in every run but a dispatch of main: each registry
// directory the head adds over the base must be its map applied to that base, and the head may
// edit no map the base holds. A main dispatch instead checks each registry-changing commit on
// HEAD's first-parent line. Either mode fails where it cannot read its history; it never passes
// having checked nothing.
func TestRegistryMoves(t *testing.T) {
	ctx := context.Background()
	dir, err := checkoutDir()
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

// registryReport reads only the declared base and normalized mode in CI. The changes job chooses
// merged-range only for a dispatch of main and head otherwise, merge groups included, without
// putting an event, ref or event file in this target. Local runs keep Head against main.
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

// checkoutDir is the checkout's directory of this package, whose history the test reads: the
// working directory under go test, and under Bazel, which runs the test in its runfiles tree of
// links to the target's files, the directory this file's link resolves to (the target runs
// outside the sandbox, so that is the checkout).
func checkoutDir() (string, error) {
	self, err := filepath.EvalSymlinks("registry_test.go")
	if err != nil {
		return "", err
	}
	return filepath.Dir(self), nil
}

// The mode is independent of the base: a move branch can commit its map before its moved files,
// while a main bypass range checks each committed move separately. Events never choose a mode
// inside the target, and a later moving origin/main never replaces the declared base.
func TestRegistryDeclaredInputs(t *testing.T) {
	testrepo.Isolate(t)
	self, err := checkoutDir()
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"old/file.txt":                     "move this file\n",
		"tools/moves/registry/fixture.txt": "registry fixture\n",
	}
	for _, name := range []string{"edited-migrations-base.sh", "fetch-depth-if-shallow.sh"} {
		path := ".github/scripts/" + name
		body, err := os.ReadFile(filepath.Join(self, "..", "..", "..", path))
		if err != nil {
			t.Fatal(err)
		}
		files[path] = string(body)
	}
	root := testrepo.Init(t, files)
	for _, name := range []string{"edited-migrations-base.sh", "fetch-depth-if-shallow.sh"} {
		if err := os.Chmod(filepath.Join(root, ".github/scripts", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	base := testrepo.Commit(t, root, nil, nil, "make base helpers executable")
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
	t.Setenv("REGISTRY_MODE", "head")
	t.Setenv("GITHUB_EVENT_NAME", "merge_group")
	t.Setenv("GITHUB_REF", "refs/heads/gh-readonly-queue/main/pr-2-ahead")
	report, err = registryReport(context.Background(), dir)
	if err != nil || len(report.Problems) != 1 || !strings.Contains(report.Problems[0].Error(), "README.md") {
		t.Fatalf("merge-group head mode did not preserve the whole-head comparison: %+v, %v", report, err)
	}
	t.Logf("preserved merge-group Head fixture: base %s, valid move %s, later unrelated README commit %s: %v", base, move, tip, report.Problems[0])
	t.Setenv("REGISTRY_HEAD_SHA", branchHead)
	if _, err := registryReport(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "REGISTRY_HEAD_SHA") {
		t.Fatalf("a declared head that does not match the read history was not refused: %v", err)
	}
	t.Setenv("REGISTRY_MODE", "not-a-mode")
	if _, err := registryReport(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "REGISTRY_MODE") {
		t.Fatalf("invalid declared mode was not refused: %v", err)
	}
}
