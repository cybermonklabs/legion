// Package registry holds one directory per structural move, tools/moves/registry/<id>/, with the
// move's map in manifest.json. Its test is each move pull request's own map test.
package registry_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/internal/testcheckout"
	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

// main is the branch a local run checks against: main as the remote has it.
const main = "origin/main"

// historyFacts names the variable that holds the runfiles path of the registry_history
// repository's facts.json (history.bzl), which the Bazel target sets.
const historyFacts = "REGISTRY_HISTORY_FACTS"

// noBase is the skip of a run with the no-base fact, CI_COMPARISON_KIND=none.
const noBase = "this run has no base (CI_COMPARISON_KIND=none): no registry map is checked against a base, and %s is not read in its place"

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
// Under Bazel the range and its history come from the registry_history repository
// (historyReport), whose fetch reads the variables from Bazel's client environment; under go test
// they come from the environment and the checkout (registryReport).
//
// With the no-base fact CI_COMPARISON_KIND=none there is no base to hold a map
// to: the test skips, naming the missing base, whatever range the environment names. The other
// tests of this package read their own fixtures' histories and run as ever.
func TestRegistryMoves(t *testing.T) {
	ctx := context.Background()
	var report check.Report
	var err error
	if facts, set := os.LookupEnv(historyFacts); set {
		report, err = historyReport(ctx, t, facts)
	} else {
		if comparison, set := os.LookupEnv("CI_COMPARISON_KIND"); set {
			if comparison != "none" {
				t.Fatalf("CI_COMPARISON_KIND is %q: a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND", comparison)
			}
			t.Skipf(noBase, main)
		}
		report, err = registryReport(ctx)
	}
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

// historyReport checks the range the registry_history repository whose facts.json is the
// runfiles path facts names (history.bzl): it skips on the no-base fact, fails on a history the
// fetch could not read, naming why, and otherwise checks the mode, base and head facts.json names
// as registryCheck does, in a copy of the repository's commits. A mode or range registryCheck
// refuses before it reads history (the state unread) is refused in an empty directory.
func historyReport(ctx context.Context, t *testing.T, facts string) (check.Report, error) {
	t.Helper()
	path := filepath.Join(os.Getenv("TEST_SRCDIR"), facts)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the registry history's facts: %v", err)
	}
	var history struct {
		State, Reason string
		Mode          *string
		Base, Head    string
	}
	if err := json.Unmarshal(raw, &history); err != nil {
		t.Fatalf("read the registry history's facts %s: %v", facts, err)
	}
	dir := t.TempDir()
	switch history.State {
	case "none":
		t.Skipf(noBase, main)
	case "unset":
		t.Fatalf("the registry history %s holds no history to check: %s", facts, history.Reason)
	case "history":
		copyTree(t, filepath.Join(filepath.Dir(path), "repo"), filepath.Join(dir, ".git"))
	case "unread":
	default:
		t.Fatalf("the registry history %s has the state %q, and history.sh writes history, none, unset or unread", facts, history.State)
	}
	return registryCheck(ctx, dir, history.Mode, history.Base, history.Head)
}

// copyTree copies the directory from, whose runfiles are links, into to as real files. The
// generated repository is a git directory alone, and the check opens a checkout, so it goes in an
// empty work tree's .git: git refuses --show-toplevel without a work tree (gitx.Open).
func copyTree(t *testing.T, from, to string) {
	t.Helper()
	entries, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(to, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		source, target := filepath.Join(from, entry.Name()), filepath.Join(to, entry.Name())
		info, err := os.Stat(source)
		if err != nil {
			t.Fatal(err)
		}
		if info.IsDir() {
			copyTree(t, source, target)
			continue
		}
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// registryReport checks the range the environment names in the checkout that holds the working
// directory (registryCheck).
func registryReport(ctx context.Context) (check.Report, error) {
	var mode *string
	if named, set := os.LookupEnv("REGISTRY_MODE"); set {
		mode = &named
	}
	return registryCheck(ctx, ".", mode, os.Getenv("REGISTRY_BASE_SHA"), os.Getenv("REGISTRY_HEAD_SHA"))
}

// registryCheck checks the range a run names (TestRegistryMoves says how) in the checkout that
// holds dir, and fails a range it cannot hold the checkout to: a mode with no base or head, a mode
// the check has not, or, in head mode, which reads the checkout's head, a head that is not the one
// the run names. mode is nil where the run names none. In CI, the leg's history step puts the
// selected base in the checkout, and ci-leg.sh validates it there.
func registryCheck(ctx context.Context, dir string, mode *string, base, head string) (check.Report, error) {
	if mode == nil {
		return check.Head(ctx, dir, main)
	}
	if base == "" || head == "" {
		return check.Report{}, fmt.Errorf("REGISTRY_MODE is %q and the range needs REGISTRY_HEAD_SHA (%q) and REGISTRY_BASE_SHA (%q): "+
			"in CI, .github/scripts/ci-leg.sh sets both from the selection; "+
			"in a local run, set REGISTRY_BASE_SHA=$(git merge-base HEAD origin/main) beside the other two, or set none of the three", *mode, head, base)
	}
	switch *mode {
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
		return check.Report{}, fmt.Errorf("REGISTRY_MODE is %q: a run names head or merged-range", *mode)
	}
}

// TestMain runs the tests in the checkout's directory of this package: the working directory
// under go test, and under Bazel, which runs the test in its runfiles tree of links to the
// target's files, the directory this file's link resolves to. Under Bazel TestRegistryMoves reads
// the registry_history repository instead (historyReport), and a test that reads another
// repository's history changes into it itself (report_test.go).
func TestMain(m *testing.M) {
	testcheckout.Main(m, "registry_test.go")
}
