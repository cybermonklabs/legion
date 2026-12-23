package runner

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func TestBuildGoStartsTestMainWithDeepInputsButRunsNoTest(t *testing.T) {
	t.Setenv("LEGION_MODEL_SEEDS", "not-from-depth")
	t.Setenv("LEGION_MODEL_CASES", "not-from-depth")
	s, m, _ := fixture(t)
	m.Depths["deep"] = manifest.Depth{Seeds: []string{"7", "11"}, Cases: "5"}
	m.GoTests[0].Tags = nil
	s.Capture, s.Packages = nil, nil
	file(t, s.Root, "mod/go.mod", "module example.com/buildfixture\n\ngo 1.27.3\n")
	file(t, s.Root, "fixed/data.json", "deep input bytes")
	file(t, s.Root, "mod/checks/main_test.go", `package checks
import (
    "fmt"
    "os"
    "testing"
)
func TestMain(m *testing.M) {
    input, err := os.ReadFile(os.Getenv("LEGION_MODEL_INPUTS"))
    if err != nil || string(input) != "deep input bytes" || os.Getenv("MODELS_DEPTH") != "deep" ||
        os.Getenv("LEGION_MODEL_SEEDS") != "7,11" || os.Getenv("LEGION_MODEL_CASES") != "5" {
        fmt.Println("TestMain did not receive the deep inputs")
        os.Exit(2)
    }
    if status := m.Run(); status != 0 {
        os.Exit(status)
    }
    fmt.Println("fixture TestMain reached its deliberate failure")
    os.Exit(7)
}
func TestComp(t *testing.T) { t.Fatal("BuildGo ran a test body") }
`)
	err := s.Runner.BuildGo(t.Context(), []manifest.Model{m})
	if err == nil || !strings.Contains(err.Error(), "fixture comparison: go test exited") ||
		!strings.Contains(err.Error(), "fixture TestMain reached its deliberate failure") {
		t.Fatalf("BuildGo = %v, want the TestMain failure after reading its deep inputs without running a test", err)
	}
}

// Count executed compiler invocations, not incidental text printed by go test -x.
func TestBuildGoLeavesRunsGoTestNothingToCompile(t *testing.T) {
	for _, tc := range []struct {
		name           string
		fill, absolute bool
	}{
		{"warm relative replacement", true, false},
		{"cold control", false, false},
		{"warm absolute replacement", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp(t.TempDir(), "compile-counter-")
			if err != nil {
				t.Fatal(err)
			}
			module := "example.com/" + filepath.Base(dir)
			counter := filepath.Join(dir, "compile")
			log := filepath.Join(dir, "compiled-packages")
			if err := os.WriteFile(counter, []byte(`#!/bin/sh
if [ "${1##*/}" = compile ]; then
  case "$TOOLEXEC_IMPORTPATH" in
    "$MODELS_TEST_MODULE"/*) printf '%s\n' "$TOOLEXEC_IMPORTPATH" >> "$MODELS_TEST_COMPILES" || exit 2 ;;
  esac
fi
exec "$@"
`), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GOFLAGS", "-toolexec="+counter)
			t.Setenv("MODELS_TEST_MODULE", module)
			t.Setenv("MODELS_TEST_COMPILES", log)
			s, m, _ := fixture(t)
			m.GoTests[0].Tags, m.GoTests[0].Run = nil, "^TestComp$"
			s.Capture = checker.Capture
			s.Packages = (&selection.Packages{Root: s.Root, Run: s.Capture}).List
			file(t, s.Root, "go.work", "go 1.27.3\n\nuse ./mod\n\nreplace "+module+"/lib => ./lib\n")
			requires := "\t" + module + "/lib v0.0.0\n"
			imports, values, replacements := "\t\""+module+"/lib\"\n", "lib.V", ""
			file(t, s.Root, "lib/go.mod", "module "+module+"/lib\n\ngo 1.27.3\n")
			file(t, s.Root, "lib/lib.go", "package lib\nconst V = \"relative\"\n")
			if tc.absolute {
				canonical, err := filepath.EvalSymlinks(s.Root)
				if err != nil {
					t.Fatal(err)
				}
				requires += "\t" + module + "/dep v0.0.0\n"
				imports += "\t\"" + module + "/dep\"\n"
				values += ", dep.V"
				replacements = "\nreplace " + module + "/dep => " + filepath.Join(canonical, "dep") + "\n"
				file(t, s.Root, "dep/go.mod", "module "+module+"/dep\n\ngo 1.27.3\n")
				file(t, s.Root, "dep/dep.go", "package dep\nconst V = \"absolute\"\n")
			}
			file(t, s.Root, "mod/go.mod", "module "+module+"\n\ngo 1.27.3\n\nrequire (\n"+requires+")\n"+replacements)
			file(t, s.Root, "mod/checks/main_test.go", "package checks\n\nimport (\n\t\"testing\"\n"+imports+")\n\nfunc TestComp(t *testing.T) { _ = []string{"+values+"} }\n")
			if tc.fill {
				if err := s.Runner.BuildGo(t.Context(), []manifest.Model{m}); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(log, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			s.model(t.Context(), selection.Model{Model: m, Stages: []string{"go-tests"}}, nil)
			if rows := s.results.Rows; len(rows) != 1 || rows[0].Verdict.Status != verdict.Pass {
				t.Fatalf("rows %+v, want one passing Go test", rows)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			var compiled []string
			for name := range strings.Lines(string(data)) {
				compiled = append(compiled, strings.TrimSuffix(name, "\n"))
			}
			mainPackage := module + "/checks.test"
			switch {
			case !tc.fill:
				if !slices.Contains(compiled, mainPackage) || len(compiled) < 2 {
					t.Fatalf("cold control compiled %q, want the test main and its package", compiled)
				}
			case tc.absolute:
				if !slices.Equal(compiled, []string{mainPackage}) {
					t.Errorf("absolute replacement compiled %q after fill, want only %q", compiled, mainPackage)
				}
			default:
				if len(compiled) != 0 {
					t.Errorf("relative replacement compiled %q after fill, want no compile", compiled)
				}
			}
		})
	}
}
