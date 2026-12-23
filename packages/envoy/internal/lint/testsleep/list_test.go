package testsleep_test

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/testsleep"
)

// baseName names the change base in findings: the test holds the base's bytes and not its commit
// id, which LEGION_BASE_SHA gives.
const baseName = "LEGION_BASE_SHA"

// TestList judges every package's list and the seed alone (testsleep.JudgeList): their form, and
// their lines against the lists and the seed at the change base, which TESTSLEEP_BASE_STATE names
// as the state file of @testsleep_base (base.bzl) in the runfiles, through the maps since the base
// in the order they apply, which TESTSLEEP_MOVES names (@moves_since_base's moves.json, moves.bzl).
// The lists come to it through //:go_sleeps_tree, and each package's go_sleep_test judges its files
// against its list (defs.bzl). Under state base it compares the lists with the base's; under none,
// the no-base fact of a run that has no base, and under unset, a run that named none, it judges the
// lists against the seed alone, which proves no shrink-only result, but where LEGION_BASE_REQUIRED
// is 1 (.bazelrc's ci configuration) unset fails, naming LEGION_BASE_SHA. It prints the state it
// compared under and, last, its result, which ends with the base state and the lines and sleeps of
// each category at the base and at the head, and records the state, the sha256 of the base's seed
// and one list, the sha256 and count of the base's lists (each package's, or the one list where the
// base still holds it), and those totals as test attributes, legion.base.state,
// legion.base.sha256.<path>, legion.base.lists.sha256, legion.base.lists.count, legion.classes.base
// and legion.classes.head, which a passing test's test.xml keeps where its test.log is not kept.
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
	if report.BaseClasses != nil {
		atBase = report.BaseClasses.String()
	}
	atHead := "none counted: " + strings.Join(report.Malformed, " and ") + " fails its form"
	if len(report.Malformed) > 1 {
		atHead = "none counted: " + strings.Join(report.Malformed, " and ") + " fail their form"
	}
	if report.HeadClasses != nil {
		atHead = report.HeadClasses.String()
	}
	t.Attr("legion.classes.base", atBase)
	t.Attr("legion.classes.head", atHead)
	totals := fmt.Sprintf("base state %s; per category, lines and sleeps at the base: %s; at the head: %s", state, atBase, atHead)
	for _, finding := range report.Findings {
		fmt.Println(finding)
	}
	if len(report.Findings) > 0 {
		t.Fatalf("%d findings, each a line above%s; %s", len(report.Findings), notes, totals)
	}
	fmt.Printf("testsleep: the lists and the seed pass%s; %s\n", notes, totals)
}

// changeBase reads @testsleep_base: the lists and the seed at the change base under state base,
// nil for a run with no base, the state, and a line that says which state the test compares under.
// It records the state and the sha256 of the base files it read as attributes of t: one for the
// seed and one for the repository's one list, each by its path, and, over the base's lists, each
// package's go_sleeps.txt or, where the base still holds it, the one list sleeps.txt,
// legion.base.lists.sha256, the sha256 of their "<path> <sha256>" lines in byte order, each ended
// by a newline, and legion.base.lists.count, their count.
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
	at := &testsleep.Base{Commit: baseName, Lists: map[string]string{}}
	files := filepath.Join(filepath.Dir(stateFile), "files")
	var digests []string
	err = filepath.WalkDir(files, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			if name == files && os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(files, name)
		if err != nil {
			return err
		}
		file := filepath.ToSlash(relative)
		content, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(content)
		switch {
		case file == testsleep.SeedPath:
			at.Seed, at.HasSeed = string(content), true
			t.Attr("legion.base.sha256."+file, hex.EncodeToString(sum[:]))
		case file == testsleep.CentralList:
			at.Central, at.HasCentral = string(content), true
			t.Attr("legion.base.sha256."+file, hex.EncodeToString(sum[:]))
			digests = append(digests, file+" "+hex.EncodeToString(sum[:]))
		case path.Base(file) == testsleep.ListName:
			at.Lists[file] = string(content)
			digests = append(digests, file+" "+hex.EncodeToString(sum[:]))
		default:
			return fmt.Errorf("%s is no file @testsleep_base reads", file)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the lists and the seed at the change base: %v", err)
	}
	slices.Sort(digests)
	var hashed strings.Builder
	for _, line := range digests {
		hashed.WriteString(line + "\n")
	}
	sum := sha256.Sum256([]byte(hashed.String()))
	t.Attr("legion.base.lists.sha256", hex.EncodeToString(sum[:]))
	t.Attr("legion.base.lists.count", strconv.Itoa(len(digests)))
	return at, state, "@testsleep_base's state is base: the lists and the seed are compared with those at " + baseName
}
