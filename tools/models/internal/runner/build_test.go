package runner

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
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
	binary := built.Args[slices.Index(built.Args, "-o")+1]
	// run: go test <tags> -trimpath -json -count=1 -run <pattern> <pkg>; BuildGo the same build
	// flags, compiling the binary to a scratch path outside the tree and running nothing.
	want := slices.DeleteFunc(slices.Clone(ran.Args), func(arg string) bool {
		return arg == "-json" || arg == "-run" || arg == m.GoTests[0].Run
	})
	want = slices.Insert(want, len(want)-1, "-c", "-o", binary)
	if !slices.Equal(built.Args, want) || !slices.Contains(built.Args, "-trimpath") || !filepath.IsAbs(binary) || strings.HasPrefix(binary, built.Dir) {
		t.Fatalf("built %v, want %v (run's %v)", built.Args, want, ran.Args)
	}
	if !slices.Equal(tests[1].Args, []string{"go", "test", "-tags", "other", "-trimpath", "-count=1", "-c", "-o", binary, "./checks"}) {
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

// BuildGo compiles the test binary and runs nothing, so a package whose TestMain exits non-zero,
// or needs what only run gives it, still builds.
func TestBuildGoDoesNotStartTheTestBinary(t *testing.T) {
	s, m, stdout := fixture(t)
	m.GoTests[0].Tags = nil
	file(t, s.Root, "mod/go.mod", "module example.com\n\ngo 1.21\n")
	file(t, s.Root, "mod/checks/main_test.go", "package checks\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(7) }\n\nfunc TestComp(t *testing.T) {}\n")
	if err := s.Runner.BuildGo(t.Context(), []manifest.Model{m}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "models: built mod ./checks in ") {
		t.Fatal(stdout)
	}
}
