package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// A fault with tests runs in the test stage: its patch goes into a tree of its own, and quint test
// reruns the named tests there. The fake quint reads the file it is given, so the verdict follows
// what the patch changed, and a patch that leaves the model alone must escape.
func TestTestFaultIsCaughtOnlyWhenItsPatchBreaksANamedTest(t *testing.T) {
	const source = "module main {\n  val guard = true\n  run refusedTest = guard\n  run otherTest = true\n}\n"
	for _, tc := range []struct {
		name, patch, status, detail string
	}{
		{"caught", "--- a/model/model.qnt\n+++ b/model/model.qnt\n@@ -1,3 +1,3 @@\n module main {\n-  val guard = true\n+  val guard = false\n   run refusedTest = guard\n",
			verdict.Pass, "caught: refusedTest failed"},
		{"control: a patch that changes nothing the tests read", "--- a/model/README.md\n+++ b/model/README.md\n@@ -1 +1 @@\n-readme\n+changed\n",
			verdict.Fail, "fault escaped: refusedTest passed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := quintFixture(t)
			m.Stages = []string{"test"}
			file(t, s.Root, "model/model.qnt", source)
			file(t, s.Root, "model/README.md", "readme\n")
			file(t, s.Root, "patches/planted.patch", tc.patch)
			m.Faults = []manifest.Fault{{Name: "planted", Patch: "patches/planted.patch", Violates: "mutex", Tests: []string{"refusedTest"}}}
			var mu sync.Mutex
			var matches []string
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if c.Args[0] == "git" {
					return checker.Capture(ctx, c)
				}
				mu.Lock()
				defer mu.Unlock()
				if c.Args[1] != "test" {
					t.Fatalf("unexpected command %v", c.Args)
				}
				data, err := os.ReadFile(c.Args[2])
				if err != nil {
					t.Fatal(err)
				}
				i := slices.Index(c.Args, "--match")
				if i < 0 {
					matches = append(matches, "")
					return checker.Output{Text: "  2 passing (2ms)\n"}
				}
				matches = append(matches, c.Args[i+1])
				if strings.Contains(string(data), "guard = false") {
					return checker.Output{Text: "\n  main\n    1) refusedTest failed after 1 test(s)\n\n  1 failed\n", Code: 1}
				}
				return checker.Output{Text: "  1 passing (2ms)\n"}
			}
			s.model(t.Context(), m, nil)
			rows := s.results.Rows
			if len(rows) != 2 || rows[0].Fault != "" || rows[0].Verdict.Status != verdict.Pass {
				t.Fatalf("rows = %+v", rows)
			}
			if fault := rows[1]; fault.Fault != "planted" || fault.Property != "mutex" || fault.Stage != "test" ||
				fault.Verdict.Status != tc.status || fault.Verdict.Detail != tc.detail || !strings.HasPrefix(fault.Bounds, "file=model/model.qnt match=^(refusedTest)$ ") {
				t.Fatalf("fault row = %+v", fault)
			}
			if slices.Sort(matches); !slices.Equal(matches, []string{"", "^(refusedTest)$"}) {
				t.Fatalf("quint test calls matched %q", matches)
			}
		})
	}
}

// A leg that runs some of the scripted faults runs the test files that declare their tests, and no other: each file costs a
// compilation of the whole model.
func TestADividedScriptedPartRunsTheFilesOfItsFaults(t *testing.T) {
	for _, tc := range []struct {
		members, files []string
	}{
		{[]string{"one"}, []string{"one.qnt"}},
		{[]string{"one", "two"}, []string{"one.qnt", "two.qnt"}},
		{nil, []string{"one.qnt", "rest.qnt", "two.qnt"}},
	} {
		s, m := quintFixture(t)
		for _, name := range []string{"one", "two", "rest"} {
			file(t, s.Root, "model/"+name+".qnt", "module "+name+" {\n  run "+name+"Test = true\n}\n")
			m.Quint.Tests = append(m.Quint.Tests, name+".qnt")
		}
		m.Quint.Tests = m.Quint.Tests[1:]
		for _, name := range []string{"one", "two"} {
			m.Faults = append(m.Faults, manifest.Fault{Name: name, Patch: "patches/planted.patch", Violates: "mutex", Tests: []string{name + "Test"}})
		}
		m.Leg = manifest.Leg{Name: "scripted", Part: manifest.PartScripted, Members: tc.members}
		m.Model, m.Stages = m.Leg.Select(m.Model), []string{"test"}
		var mu sync.Mutex
		var files []string
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			if c.Args[1] == "test" && !slices.Contains(c.Args, "--match") {
				mu.Lock()
				defer mu.Unlock()
				files = append(files, filepath.Base(c.Args[2]))
			}
			return checker.Output{Text: "  1 passing (2ms)\n"}
		}
		s.model(t.Context(), m, nil)
		if slices.Sort(files); !slices.Equal(files, tc.files) {
			t.Errorf("a part of the faults %q runs %q, want %q", tc.members, files, tc.files)
		}
	}
}

// A fault runs beside the one file that declares its test, and counts for nothing where that file fails without it.
func TestATestFaultIsNoneWhereItsFileFailsWithoutIt(t *testing.T) {
	s, m := quintFixture(t)
	m.Stages = []string{"test"}
	file(t, s.Root, "model/model.qnt", "module main {\n  run refusedTest = true\n}\n")
	file(t, s.Root, "model/README.md", "readme\n")
	file(t, s.Root, "patches/planted.patch", "--- a/model/README.md\n+++ b/model/README.md\n@@ -1 +1 @@\n-readme\n+changed\n")
	m.Faults = []manifest.Fault{{Name: "planted", Patch: "patches/planted.patch", Violates: "mutex", Tests: []string{"refusedTest"}}}
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		return checker.Output{Text: "\n  main\n    1) refusedTest failed after 1 test(s)\n\n  1 failed\n", Code: 1}
	}
	s.model(t.Context(), m, nil)
	rows := s.results.Rows
	if len(rows) != 2 || rows[1].Verdict.Status == verdict.Pass || rows[1].Verdict.Detail != "unpatched tests did not pass: model/model.qnt" {
		t.Fatalf("rows = %+v", rows)
	}
}
