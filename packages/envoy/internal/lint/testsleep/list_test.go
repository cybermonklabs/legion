package testsleep_test

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/testsleep"
)

// baseName names the change base in findings: the test holds the base's bytes and not its commit
// id, which LEGION_BASE_SHA gives.
const baseName = "LEGION_BASE_SHA"

// TestList judges the list and the seed alone (testsleep.JudgeList): their form, and their lines
// against the list and the seed at the change base, which TESTSLEEP_BASE_STATE names as the state
// file of @testsleep_base (bazel/change_base.bzl) in the runfiles, through the maps since the base in
// the order they apply, which TESTSLEEP_MOVES names (@moves_since_base's moves.json, moves.bzl).
// Each package's go_sleep_test judges its files against its lines (defs.bzl). Under state base it
// compares the list with the base's; under none, the no-base fact of a run that has no base, and
// under unset, a run that named none, it judges the list against the seed alone, which proves no
// shrink-only result, but where LEGION_BASE_REQUIRED is 1 (.bazelrc's ci configuration) unset
// fails, naming LEGION_BASE_SHA. It prints the state it compared under and, last, its result, which
// ends with the base state and the lines and sleeps of each category at the base and at the head,
// and records the state, the sha256 of each file of the base it compared with and those totals as
// test attributes, legion.base.state, legion.base.sha256.<path>, legion.classes.base and
// legion.classes.head, which a passing test's test.xml keeps where its test.log is not kept.
func TestList(t *testing.T) {
	srcdir := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	workspace := os.Getenv("TEST_WORKSPACE")
	if srcdir == "" || workspace == "" {
		t.Fatal("TEST_SRCDIR or TEST_WORKSPACE is unset: run bazel test //packages/envoy/internal/lint/testsleep:testsleep_test, or, in a checkout, sleeplist check")
	}
	base, state, compared := changeBase(t, srcdir)
	fmt.Println("testsleep:", compared)
	moves, err := os.ReadFile(filepath.Join(srcdir, filepath.FromSlash(os.Getenv("TESTSLEEP_MOVES"))))
	if err != nil {
		t.Fatalf("read @moves_since_base's moves.json, which TESTSLEEP_MOVES names: %v", err)
	}
	report, err := testsleep.JudgeList(filepath.Join(srcdir, workspace), base, string(moves))
	if err != nil {
		t.Fatal(err)
	}
	notes := ""
	if len(report.Notes) > 0 {
		notes = "; " + strings.Join(report.Notes, "; ")
	}
	atBase := "none, as the run has no base"
	switch {
	case report.BaseClasses != nil:
		atBase = report.BaseClasses.String()
	case base != nil:
		atBase = "none, as the base holds #6934's list, which has no categories"
	}
	t.Attr("legion.classes.base", atBase)
	t.Attr("legion.classes.head", report.HeadClasses.String())
	totals := fmt.Sprintf("base state %s; per category, lines and sleeps at the base: %s; at the head: %s", state, atBase, report.HeadClasses)
	for _, finding := range report.Findings {
		fmt.Println(finding)
	}
	if len(report.Findings) > 0 {
		t.Fatalf("%d findings, each a line above%s; %s", len(report.Findings), notes, totals)
	}
	fmt.Printf("testsleep: the list and the seed pass%s; %s\n", notes, totals)
}

// changeBase reads @testsleep_base: the list and the seed at the change base under state base,
// nil for a run with no base, the state, and a line that says which state the test compares under.
// It records the state, and the sha256 of each base file it read, as attributes of t.
func changeBase(t *testing.T, srcdir string) (*testsleep.Base, string, string) {
	t.Helper()
	rel := os.Getenv("TESTSLEEP_BASE_STATE")
	if rel == "" || !filepath.IsLocal(filepath.FromSlash(rel)) {
		t.Fatalf("TESTSLEEP_BASE_STATE must name @testsleep_base's state file as a relative path inside the test's runfiles, got %q", rel)
	}
	stateFile := filepath.Join(srcdir, filepath.FromSlash(rel))
	text, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatalf("read @testsleep_base's state: %v", err)
	}
	state := strings.TrimSpace(string(text))
	t.Attr("legion.base.state", state)
	switch state {
	case "base":
	case "none":
		return nil, state, "@testsleep_base's state is none, the no-base fact CI_COMPARISON_KIND=none"
	case "unset":
		if os.Getenv("LEGION_BASE_REQUIRED") == "1" {
			t.Fatal("no change base: LEGION_BASE_SHA is unset in Bazel's environment, which @testsleep_base reads, and LEGION_BASE_REQUIRED=1 requires one: pass --repo_env=LEGION_BASE_SHA=<commit>, the commit the change lands onto (in a checkout, git merge-base HEAD origin/main)")
		}
		return nil, state, "@testsleep_base's state is unset, as LEGION_BASE_SHA is unset in Bazel's environment: pass --repo_env=LEGION_BASE_SHA=<commit> to compare with a change base"
	default:
		t.Fatalf("@testsleep_base's state file %s holds %q, not base, none or unset", stateFile, state)
	}
	dir := filepath.Dir(stateFile)
	want := testsleep.SeedPath + "\n" + testsleep.ListPath + "\n"
	if paths, err := os.ReadFile(filepath.Join(dir, "paths")); err != nil || string(paths) != want {
		t.Fatalf("@testsleep_base reads %q at the base (%v), and the test compares %q: name those paths in MODULE.bazel's testsleep_base", paths, err, want)
	}
	at := &testsleep.Base{Commit: baseName}
	for _, each := range []struct {
		file string
		text *string
		has  *bool
	}{{testsleep.ListPath, &at.List, &at.HasList}, {testsleep.SeedPath, &at.Seed, &at.HasSeed}} {
		content, err := os.ReadFile(filepath.Join(dir, "files", filepath.FromSlash(each.file)))
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			t.Fatalf("read %s at the change base: %v", each.file, err)
		default:
			*each.text, *each.has = string(content), true
			sum := sha256.Sum256(content)
			t.Attr("legion.base.sha256."+each.file, hex.EncodeToString(sum[:]))
		}
	}
	return at, state, "@testsleep_base's state is base: the list and the seed are compared with those at " + baseName
}
