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

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/testsleep"
)

const baseName = "LEGION_BASE_SHA"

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
