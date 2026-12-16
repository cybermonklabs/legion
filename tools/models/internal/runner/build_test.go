package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// BuildGo writes, with go test -c and run's build flags, each entry's test binary, its fuzz build
// and the test binary of each fault of a property the entry decides, in the fault's patched tree, at
// the paths GoBinary names; a fault of a property no Go test decides gets none. Each builds in its
// own scratch tree, under that tree's workspace, as run's check does. First it builds the SDK's
// test2json, outside any workspace.
func TestBuildGoWritesEachTestBinaryRunRuns(t *testing.T) {
	s, m, stdout := fixture(t)
	file(t, s.Root, "source/logic.go", "package source\n\nconst V = 1\n")
	file(t, s.Root, "faults/edit.patch", "--- a/source/logic.go\n+++ b/source/logic.go\n@@ -1,3 +1,3 @@\n package source\n \n-const V = 1\n+const V = 2\n")
	m.GoTests[0].Run, m.GoTests[0].Fuzz = "^TestComp$", "FuzzComp"
	tagged := m.GoTests[0]
	tagged.Name, tagged.Tags, tagged.Fuzz = "tagged", []string{"other"}, ""
	m.GoTests = append(m.GoTests, tagged)
	m.Properties = append(m.Properties, manifest.Property{Name: "other", Kind: "hold"})
	m.Faults = []manifest.Fault{{Name: "edit", Patch: "faults/edit.patch", Violates: "agrees"}, {Name: "elsewhere", Patch: "faults/edit.patch", Violates: "other"}}
	var builds []checker.Command
	var patched []string
	var converter checker.Command
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if c.Args[0] == "go" && c.Args[1] == "build" {
			converter = c
		}
		if c.Args[0] == "go" && c.Args[1] == "test" {
			builds = append(builds, c)
			logic, _ := os.ReadFile(filepath.Join(filepath.Dir(c.Dir), "source/logic.go"))
			patched = append(patched, strings.TrimSpace(strings.Split(string(logic), "\n")[2]))
		}
		if i := slices.Index(c.Args, "-o"); i > 0 {
			if err := os.WriteFile(c.Args[i+1], []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		return checker.Output{}
	}
	out := t.TempDir()
	if err := s.Runner.BuildGo(t.Context(), []manifest.Model{m}, out); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(converter.Args, []string{"go", "build", "-trimpath", "-o", Test2JSON(out), "cmd/test2json"}) || converter.Env["GOWORK"] != "off" {
		t.Errorf("test2json build: %v with GOWORK %q", converter.Args, converter.Env["GOWORK"])
	}
	want := [][]string{
		{"go", "test", "-tags", "linux_model,lean", "-c", "-trimpath", "-o", GoBinary(out, m, m.GoTests[0], false, ""), "./checks"},
		{"go", "test", "-tags", "linux_model,lean", "-c", "-trimpath", "-fuzz", "^FuzzComp$", "-o", GoBinary(out, m, m.GoTests[0], true, ""), "./checks"},
		{"go", "test", "-tags", "linux_model,lean", "-c", "-trimpath", "-o", GoBinary(out, m, m.GoTests[0], false, "edit"), "./checks"},
		{"go", "test", "-tags", "other", "-c", "-trimpath", "-o", GoBinary(out, m, tagged, false, ""), "./checks"},
	}
	if len(builds) != len(want) {
		t.Fatalf("built %d binaries, want %d: %v", len(builds), len(want), builds)
	}
	for i, c := range builds {
		if !slices.Equal(c.Args, want[i]) {
			t.Errorf("build %d: %v, want %v", i, c.Args, want[i])
		}
		if filepath.Base(c.Dir) != "mod" || c.Env["GOWORK"] != filepath.Join(filepath.Dir(c.Dir), "go.work") {
			t.Errorf("build %d ran in %s with GOWORK %s, want its tree's mod and its tree's workspace", i, c.Dir, c.Env["GOWORK"])
		}
	}
	if !slices.Equal(patched, []string{"const V = 1", "const V = 1", "const V = 2", "const V = 1"}) {
		t.Errorf("the trees' source: %v, want the fault's build alone in the patched tree", patched)
	}
	if want := GoBinary(out, m, m.GoTests[0], false, "edit"); want != filepath.Join(out, "fixture", "comparison", "faults", "edit") {
		t.Errorf("GoBinary of the fault: %s", want)
	}
	for _, line := range []string{"./checks (tags linux_model,lean) in ", "./checks (tags linux_model,lean) fuzz FuzzComp in ", "./checks (tags linux_model,lean) fault edit in ", "./checks (tags other) in "} {
		if !strings.Contains(stdout.String(), "models: built mod "+line) {
			t.Errorf("no line %q in %s", line, stdout)
		}
	}
}

// A go test -c that writes no binary (a package with no test files) fails the build, naming where
// the binary should be; so does a go build of test2json that writes none.
func TestBuildGoRefusesABuildThatWritesNoBinary(t *testing.T) {
	s, m, _ := fixture(t)
	writes := func(sub string) func(context.Context, checker.Command) checker.Output {
		return func(_ context.Context, c checker.Command) checker.Output {
			if c.Args[1] == sub {
				if err := os.WriteFile(c.Args[slices.Index(c.Args, "-o")+1], []byte("#!/bin/sh\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			return checker.Output{}
		}
	}
	out := t.TempDir()
	s.Capture = writes("build")
	err := s.Runner.BuildGo(t.Context(), []manifest.Model{m}, out)
	if err == nil || !strings.Contains(err.Error(), "go test -c wrote no test binary at "+GoBinary(out, m, m.GoTests[0], false, "")) {
		t.Fatalf("BuildGo with no test binary: %v", err)
	}
	out = t.TempDir()
	s.Capture = writes("test")
	err = s.Runner.BuildGo(t.Context(), []manifest.Model{m}, out)
	if err == nil || !strings.Contains(err.Error(), "wrote no "+Test2JSON(out)) {
		t.Fatalf("BuildGo with no test2json: %v", err)
	}
}

// run with Options.GoBinaries runs the binaries BuildGo wrote for the go-tests stage, the fuzz stage
// and a Go fault, and starts no go test or go build: after the build, the package's test is edited
// so that a test built from it fails, and the three checks still give the binaries' results. The
// control runs the go-tests stage without the binaries, which builds the edited test and fails;
// and a fault whose binary is missing is NORESULT, naming the path.
func TestRunRunsTheBinariesBuildGoWrote(t *testing.T) {
	s, m, _ := fixture(t)
	s.Capture, s.Packages = nil, nil
	// A module no earlier test built.
	unique := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name()) + strconv.FormatInt(time.Now().UnixNano(), 10)
	file(t, s.Root, "go.work", "go 1.21\n\nuse ./mod\n")
	file(t, s.Root, "mod/go.mod", "module example.com/"+unique+"\n\ngo 1.21\n")
	file(t, s.Root, "mod/checks/logic.go", "package checks\n\nconst V = 1\n\nconst Name = \""+unique+"\"\n")
	comparison := func(body string) string {
		return "package checks\n\nimport \"testing\"\n\n" +
			"func TestComp(t *testing.T) {\n" + body + "}\n\n" +
			"func FuzzComp(f *testing.F) {\n\tf.Add(1)\n\tf.Fuzz(func(t *testing.T, n int) { _ = n + V })\n}\n"
	}
	file(t, s.Root, "mod/checks/main_test.go", comparison("\tif V != 1 {\n\t\tt.Fatal(Name)\n\t}\n"))
	file(t, s.Root, "faults/edit.patch", "--- a/mod/checks/logic.go\n+++ b/mod/checks/logic.go\n@@ -1,5 +1,5 @@\n package checks\n \n-const V = 1\n+const V = 2\n \n const Name = \""+unique+"\"\n")
	m.Code = []string{"mod/checks/logic.go"}
	m.GoTests = []manifest.GoTest{{Name: "comparison", Module: "mod", Package: "./checks", Run: "^TestComp$", Fuzz: "FuzzComp"}}
	m.Faults = []manifest.Fault{{Name: "edit", Patch: "faults/edit.patch", Violates: "agrees"}}
	depth := manifest.Depth{Fuzz: "1s"}
	m.Depths["ci"] = depth
	out := t.TempDir()
	if err := s.Runner.BuildGo(t.Context(), []manifest.Model{m}, out); err != nil {
		t.Fatal(err)
	}
	// A test built from the source now fails; the binaries were built before the edit.
	file(t, s.Root, "mod/checks/main_test.go", comparison("\tt.Fatal(\"edited after the build\")\n"))
	var mu sync.Mutex
	var started [][]string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		mu.Lock()
		started = append(started, c.Args)
		mu.Unlock()
		return checker.Capture(ctx, c)
	}
	s.Packages = (&selection.Packages{Root: s.Root, Run: s.Capture}).List
	s.options.GoBinaries = out
	if row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", depth, false); err != nil || row.Verdict.Status != verdict.Pass {
		t.Fatalf("go-tests stage from the binary: %+v %v", row, err)
	}
	if row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", depth, true); err != nil || row.Verdict.Status != verdict.Pass {
		t.Fatalf("fuzz stage from the binary: %+v %v", row, err)
	}
	passed := report.Row{Model: m.ID, Property: "agrees", Stage: "go-tests", Verdict: verdict.Verdict{Status: verdict.Pass}}
	if rows := s.goFault(t.Context(), m, m.Faults[0], m.GoTests[0], "", "", depth, passed); len(rows) != 1 || rows[0].Verdict.Status != verdict.Pass {
		t.Fatalf("the fault's binary did not catch it: %+v", rows)
	}
	for _, args := range started {
		if len(args) > 1 && args[0] == "go" && (args[1] == "test" || args[1] == "build" || args[1] == "tool") {
			t.Errorf("a check started %v; with the binaries none builds", args)
		}
	}
	if !slices.ContainsFunc(started, func(args []string) bool {
		return len(args) > 2 && slices.Equal(args[:2], []string{Test2JSON(out), "-t"}) && slices.Contains(args, GoBinary(out, m, m.GoTests[0], true, ""))
	}) {
		t.Errorf("no check ran the fuzz binary through build-go's test2json: %v", started)
	}
	if err := os.Remove(GoBinary(out, m, m.GoTests[0], false, "edit")); err != nil {
		t.Fatal(err)
	}
	if rows := s.goFault(t.Context(), m, m.Faults[0], m.GoTests[0], "", "", depth, passed); len(rows) != 1 || rows[0].Verdict.Status != verdict.NoResult || !strings.Contains(rows[0].Verdict.Detail, "no prebuilt Go test binary at "+GoBinary(out, m, m.GoTests[0], false, "edit")) {
		t.Fatalf("a missing fault binary: %+v", rows)
	}
	s.options.GoBinaries = ""
	if row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", depth, false); err != nil || row.Verdict.Status != verdict.Fail {
		t.Fatalf("control: go test of the edited source gave %+v %v, want FAIL", row, err)
	}
}
