package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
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

// BuildGo's go test is run's, flag for flag, in a tree of the same shape and in the same
// environment, but runs no test; a package two entries share under the same tags is built once,
// and a package under other tags is built again.
func TestBuildGoBuildsWhatRunsGoTestBuilds(t *testing.T) {
	s, m, stdout := fixture(t)
	m.GoTests[0].Run = "^TestComp$"
	again := m.GoTests[0]
	again.Name, again.Run = "again", "^TestAgain$"
	tagged := m.GoTests[0]
	tagged.Name, tagged.Tags = "tagged", []string{"other"}
	m.GoTests = append(m.GoTests, again, tagged)
	var tests []checker.Command
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "go" && c.Args[1] == "test" {
			tests = append(tests, c)
		}
		switch {
		case c.Args[1] == "list":
			return checker.Output{Text: goPackage + "\n"}
		case slices.Contains(c.Args, "-json"):
			return checker.Output{Text: goEvents("TestComp", "pass")}
		}
		return checker.Output{}
	}
	s.model(t.Context(), selection.Model{Model: m, Stages: []string{"go-tests"}}, nil)
	if len(tests) != 1 {
		t.Fatalf("run's go tests: %v", tests)
	}
	ran := tests[0]
	tests = nil
	if err := s.Runner.BuildGo(t.Context(), []manifest.Model{m}); err != nil {
		t.Fatal(err)
	}
	if len(tests) != 2 {
		t.Fatalf("built %d times, want once per package and tags: %v", len(tests), tests)
	}
	built := tests[0]
	// run: go test <tags> -trimpath -count=1 -json -run <pattern> <pkg>; BuildGo the same build
	// flags, starting the binary and running no test.
	want := slices.DeleteFunc(slices.Clone(ran.Args), func(arg string) bool { return arg == "-json" })
	want[slices.Index(want, m.GoTests[0].Run)] = "^$"
	if !slices.Equal(built.Args, want) || !slices.Contains(built.Args, "-trimpath") {
		t.Fatalf("built %v, want %v (run's %v)", built.Args, want, ran.Args)
	}
	if !slices.Equal(tests[1].Args, []string{"go", "test", "-tags", "other", "-trimpath", "-count=1", "-run", "^$", "./checks"}) {
		t.Fatalf("the tagged build: %v", tests[1].Args)
	}
	// The paths the environment names, relative to the command's own scratch tree.
	inTree := func(c checker.Command, name string) string {
		return strings.TrimPrefix(c.Env[name], strings.TrimSuffix(c.Dir, string(filepath.Separator)+"mod"))
	}
	if filepath.Base(built.Dir) != "mod" || filepath.Base(ran.Dir) != "mod" ||
		inTree(built, "GOWORK") != inTree(ran, "GOWORK") || inTree(built, "LEGION_MODEL_INPUTS") != inTree(ran, "LEGION_MODEL_INPUTS") {
		t.Fatalf("built in %s with %v, run in %s with %v", built.Dir, built.Env, ran.Dir, ran.Env)
	}
	if !strings.Contains(stdout.String(), "models: built mod ./checks (tags linux_model,lean) in 0.0s\n") || !strings.Contains(stdout.String(), "models: built mod ./checks (tags other) in 0.0s\n") {
		t.Fatal(stdout)
	}
}

// BuildGo starts the binary it built, running no test, so a TestMain that fails at its start fails
// the fill and names the package: the fill must give it what it needs.
func TestBuildGoStartsTheTestBinaryRunningNoTest(t *testing.T) {
	s, m, _ := fixture(t)
	m.GoTests[0].Tags = nil
	s.Capture, s.Packages = nil, nil
	file(t, s.Root, "mod/go.mod", "module example.com\n\ngo 1.21\n")
	file(t, s.Root, "mod/checks/main_test.go", "package checks\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { fmt.Println(\"TestMain needs a database\"); os.Exit(7) }\n\nfunc TestComp(t *testing.T) {}\n")
	err := s.Runner.BuildGo(t.Context(), []manifest.Model{m})
	if err == nil || !strings.Contains(err.Error(), "fixture comparison: go test exited 1") || !strings.Contains(err.Error(), "TestMain needs a database") {
		t.Fatalf("BuildGo: %v", err)
	}
}

// BuildGo shares with run's check of the entry at the deep depth what goEnv gives both: the tree's
// own workspace, the depth's name, the deep depth's Go inputs, and its seeds and cases in place of
// the ones the caller exported. The fixture's session and BuildGo start from the same environment,
// the caller's, so the two environments here match variable for variable, but for the scratch tree
// and the work directory each names; what run adds to its own session's environment is outside
// this test.
func TestBuildGoSharesTheDeepDepthsInputsSeedsAndCasesWithRun(t *testing.T) {
	t.Setenv("LEGION_MODEL_SEEDS", "not-from-depth")
	t.Setenv("LEGION_MODEL_CASES", "not-from-depth")
	s, m, _ := fixture(t)
	s.options.Depth = "deep"
	m.Depths["deep"] = manifest.Depth{Seeds: []string{"7", "11"}, Cases: "5"}
	m.GoTests[0].Run = "^TestComp$"
	var tests []checker.Command
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		switch {
		case c.Args[1] == "list":
			return checker.Output{Text: goPackage + "\n"}
		case c.Args[1] != "test":
			return checker.Output{}
		}
		tests = append(tests, c)
		return checker.Output{Text: goEvents("TestComp", "pass")}
	}
	s.model(t.Context(), selection.Model{Model: m, Stages: []string{"go-tests"}}, nil)
	if err := s.Runner.BuildGo(t.Context(), []manifest.Model{m}); err != nil {
		t.Fatal(err)
	}
	if len(tests) != 2 || !slices.Contains(tests[0].Args, "-json") || !slices.Contains(tests[1].Args, "^$") {
		t.Fatalf("go tests %v, want run's check, then the fill", tests)
	}
	// Each variable, with the command's own scratch tree named <tree> and the work directory that
	// holds the tree <work>.
	inTree := func(c checker.Command) map[string]string {
		tree := strings.TrimSuffix(c.Dir, string(filepath.Separator)+"mod")
		env := map[string]string{}
		for key, value := range c.Env {
			env[key] = strings.ReplaceAll(strings.ReplaceAll(value, tree, "<tree>"), filepath.Dir(tree), "<work>")
		}
		return env
	}
	ran, built := inTree(tests[0]), inTree(tests[1])
	for key := range maps.Keys(ran) {
		if built[key] != ran[key] {
			t.Errorf("%s: the fill has %q, run's check %q", key, built[key], ran[key])
		}
	}
	for key := range maps.Keys(built) {
		if _, ok := ran[key]; !ok {
			t.Errorf("%s: the fill has %q, run's check none", key, built[key])
		}
	}
	if built["LEGION_MODEL_SEEDS"] != "7,11" || built["LEGION_MODEL_CASES"] != "5" || built["LEGION_MODEL_INPUTS"] != "<tree>/fixed/data.json" {
		t.Fatalf("the fill's seeds %q, cases %q, inputs %q; want the deep depth's", built["LEGION_MODEL_SEEDS"], built["LEGION_MODEL_CASES"], built["LEGION_MODEL_INPUTS"])
	}
	if built["GOWORK"] != "<tree>/go.work" || built["MODELS_DEPTH"] != "deep" || built["LEGION_TEST_MODEL_TRACE_CACHE"] != "<work>/traces" {
		t.Fatalf("the fill's workspace %q, depth %q, trace cache %q; want the tree's, deep and the work directory's", built["GOWORK"], built["MODELS_DEPTH"], built["LEGION_TEST_MODEL_TRACE_CACHE"])
	}
}

// A build-go fill leaves run's go test nothing to compile: after it, the check's go test of the same
// entry compiles no package, the test main included, and only links. The test imports a module the
// root go.work replaces with a relative path: Go puts each replacement's path as written into the
// test main's build information, which the compile's action ID hashes, and the tree keeps the
// checkout's relative text, so the fill's tree and the check's, two directories, write it the same.
// The exception the README names: where the test also imports a module its go.mod replaces by an
// absolute path, which each tree writes as its own absolute path, the check compiles the test main
// again, and only it. The control is run's go test on a cache that holds only the package's
// dependencies, which compiles the package and its test main.
func TestBuildGoLeavesRunsGoTestNothingToCompile(t *testing.T) {
	compiled := func(t *testing.T, fill, absolute bool) []string {
		t.Helper()
		s, m, _ := fixture(t)
		m.GoTests[0].Tags, m.GoTests[0].Run = nil, "^TestComp$"
		s.Capture, s.Packages = nil, nil
		root, err := filepath.EvalSymlinks(s.Root)
		if err != nil {
			t.Fatal(err)
		}
		// A package no earlier test built, so the cache holds none of its own entries.
		unique := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name()) + strconv.FormatInt(time.Now().UnixNano(), 10)
		file(t, s.Root, "go.work", "go 1.21\n\nuse ./mod\n\nreplace example.com/"+unique+"/lib => ./lib\n")
		requires, replaces, imports, uses := "\texample.com/"+unique+"/lib v0.0.0\n", "", "\t\"example.com/"+unique+"/lib\"\n", "lib.V"
		if absolute {
			requires += "\texample.com/" + unique + "/dep v0.0.0\n"
			replaces = "\nreplace example.com/" + unique + "/dep => " + filepath.Join(root, "dep") + "\n"
			imports, uses = "\t\"example.com/"+unique+"/dep\"\n"+imports, uses+", dep.V"
		}
		file(t, s.Root, "mod/go.mod", "module example.com/"+unique+"\n\ngo 1.21\n\nrequire (\n"+requires+")\n"+replaces)
		for _, name := range []string{"lib", "dep"} {
			file(t, s.Root, name+"/go.mod", "module example.com/"+unique+"/"+name+"\n\ngo 1.21\n")
			file(t, s.Root, name+"/"+name+".go", "package "+name+"\n\nconst V = \""+unique+"\"\n")
		}
		file(t, s.Root, "mod/checks/main_test.go", "package checks\n\nimport (\n\t\"testing\"\n\n"+imports+")\n\nfunc TestComp(t *testing.T) { _ = []string{"+uses+"} }\n")
		if fill {
			if err := s.Runner.BuildGo(t.Context(), []manifest.Model{m}); err != nil {
				t.Fatal(err)
			}
		}
		var packages []string
		var mu sync.Mutex
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			test := c.Args[0] == "go" && c.Args[1] == "test"
			if test {
				c.Args = slices.Insert(slices.Clone(c.Args), 2, "-x") // -x prints the commands; it keys no action.
			}
			out := checker.Capture(ctx, c)
			for line := range strings.Lines(out.Text + out.Stderr) {
				var event struct{ ImportPath, Action, Output string }
				if !test {
					continue
				}
				if json.Unmarshal([]byte(line), &event) == nil {
					line = event.Output // go test -json gives -x's lines as build-output events.
				}
				if strings.Contains(line, "/compile ") {
					mu.Lock()
					packages = append(packages, cmp.Or(event.ImportPath, strings.TrimSpace(line)))
					mu.Unlock()
				}
			}
			return out
		}
		s.Packages = (&selection.Packages{Root: s.Root, Run: s.Capture}).List
		s.model(t.Context(), selection.Model{Model: m, Stages: []string{"go-tests"}}, nil)
		if rows := s.results.Rows; len(rows) != 1 || rows[0].Verdict.Status != verdict.Pass {
			t.Fatalf("rows %+v", rows)
		}
		return packages
	}
	if got := compiled(t, true, false); len(got) != 0 {
		t.Errorf("after the fill, run's go test compiled %v, want nothing", got)
	}
	if got := compiled(t, false, false); len(got) == 0 {
		t.Error("control: without the fill, run's go test compiled nothing, so this test cannot see a compile")
	}
	if got := compiled(t, true, true); len(got) != 1 || !strings.HasSuffix(got[0], "/checks.test") {
		t.Errorf("after the fill, with an absolute replacement, run's go test compiled %v, want the test main alone", got)
	}
}

// The fill also covers the fuzz stage's build and each Go fault's: after it, the fuzz stage's go
// test compiles nothing, and neither does the go test of a fault that edits the package's own
// source, in the fault's patched tree. A fault of a property no Go test decides gets no fill. The
// control is the same two checks on a cache the fill did not fill, which compile both.
func TestBuildGoLeavesTheFuzzStageAndGoFaultsNothingToCompile(t *testing.T) {
	compiled := func(t *testing.T, fill bool) (fuzz, fault []string, built string) {
		t.Helper()
		s, m, stdout := fixture(t)
		s.Capture, s.Packages = nil, nil
		// A module no earlier test built, so the cache holds none of its own entries.
		unique := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name()) + strconv.FormatInt(time.Now().UnixNano(), 10)
		file(t, s.Root, "go.work", "go 1.21\n\nuse ./mod\n")
		file(t, s.Root, "mod/go.mod", "module example.com/"+unique+"\n\ngo 1.21\n")
		file(t, s.Root, "mod/checks/logic.go", "package checks\n\nconst V = 1\n\nconst Name = \""+unique+"\"\n")
		file(t, s.Root, "mod/checks/main_test.go", "package checks\n\nimport \"testing\"\n\n"+
			"func TestComp(t *testing.T) {\n\tif V != 1 {\n\t\tt.Fatal(Name)\n\t}\n}\n\n"+
			"func FuzzComp(f *testing.F) {\n\tf.Add(1)\n\tf.Fuzz(func(t *testing.T, n int) { _ = n + V })\n}\n")
		file(t, s.Root, "faults/edit.patch", "--- a/mod/checks/logic.go\n+++ b/mod/checks/logic.go\n@@ -1,5 +1,5 @@\n package checks\n \n-const V = 1\n+const V = 2\n \n const Name = \""+unique+"\"\n")
		m.Code = []string{"mod/checks/logic.go"}
		m.GoTests = []manifest.GoTest{{Name: "comparison", Module: "mod", Package: "./checks", Run: "^TestComp$", Fuzz: "FuzzComp"}}
		m.Properties = append(m.Properties, manifest.Property{Name: "other", Kind: "hold"})
		m.Faults = []manifest.Fault{{Name: "edit", Patch: "faults/edit.patch", Violates: "agrees"}, {Name: "elsewhere", Patch: "faults/edit.patch", Violates: "other"}}
		depth := manifest.Depth{Fuzz: "1s"}
		m.Depths["ci"] = depth
		if fill {
			if err := s.Runner.BuildGo(t.Context(), []manifest.Model{m}); err != nil {
				t.Fatal(err)
			}
		}
		var mu sync.Mutex
		var packages *[]string
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			test := c.Args[0] == "go" && c.Args[1] == "test"
			if test {
				c.Args = slices.Insert(slices.Clone(c.Args), 2, "-x") // -x prints the commands; it keys no action.
			}
			out := checker.Capture(ctx, c)
			for line := range strings.Lines(out.Text + out.Stderr) {
				var event struct{ ImportPath, Output string }
				if !test {
					continue
				}
				if json.Unmarshal([]byte(line), &event) == nil {
					line = event.Output
				}
				if strings.Contains(line, "/compile ") {
					mu.Lock()
					*packages = append(*packages, cmp.Or(event.ImportPath, strings.TrimSpace(line)))
					mu.Unlock()
				}
			}
			return out
		}
		s.Packages = (&selection.Packages{Root: s.Root, Run: s.Capture}).List
		packages = &fuzz
		if row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", depth, true); err != nil || row.Verdict.Status != verdict.Pass {
			t.Fatalf("fuzz stage: %+v %v", row, err)
		}
		packages = &fault
		rows := s.goFault(t.Context(), m, m.Faults[0], m.GoTests[0], "", "", depth, report.Row{Model: m.ID, Property: "agrees", Stage: "go-tests", Verdict: verdict.Verdict{Status: verdict.Pass}})
		if len(rows) != 1 || rows[0].Verdict.Status != verdict.Pass {
			t.Fatalf("the fault was not caught: %+v", rows)
		}
		return fuzz, fault, stdout.String()
	}
	fuzz, fault, built := compiled(t, true)
	if len(fuzz) != 0 || len(fault) != 0 {
		t.Errorf("after the fill, the fuzz stage compiled %v and the fault's go test %v, want nothing", fuzz, fault)
	}
	if !strings.Contains(built, " ./checks fuzz FuzzComp in ") || !strings.Contains(built, " ./checks fault edit in ") || strings.Contains(built, "fault elsewhere") {
		t.Errorf("the fill's builds: %s", built)
	}
	if fuzz, fault, _ := compiled(t, false); len(fuzz) == 0 || len(fault) == 0 {
		t.Errorf("control: without the fill, the fuzz stage compiled %v and the fault's go test %v, so this test cannot see a compile", fuzz, fault)
	}
}
