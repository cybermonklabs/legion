package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

const binaryVariable = "MODELS_FIXTURE_TEST"

func prebuiltFixture(t *testing.T) (*session, manifest.Model, string) {
	t.Helper()
	s, m, _ := fixture(t)
	m.GoTests[0].Binary = binaryVariable
	dir := t.TempDir()
	file(t, dir, "checks.test", "")
	binary := filepath.Join(dir, "checks.test")
	s.env[binaryVariable] = binary
	for _, name := range []string{test2jsonVariable, "RUNFILES_DIR", "TEST_SRCDIR"} {
		delete(s.env, name)
	}
	return s, m, binary
}

func goList(c checker.Command) bool { return c.Args[0] == "go" && c.Args[1] == "list" }

func TestAPrebuiltBinaryReportsItsSelectedTests(t *testing.T) {
	const child = "MODELS_PREBUILT_CHILD"
	if mode := os.Getenv(child); mode != "" {
		if _, err := os.ReadFile("testdata/case"); err != nil {
			t.Fatal(err)
		}
		if os.Getenv("XML_OUTPUT_FILE") != "" {
			t.Fatal("the replay can overwrite the enclosing XML report")
		}
		if os.Getenv("GO_TEST_WRAP") != "0" {
			t.Fatal("the replay still uses the enclosing XML wrapper")
		}
		if mode == "fail" {
			t.Fatal("planted model disagreement")
		}
		return
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"pass", "fail"} {
		t.Run(mode, func(t *testing.T) {
			s, m, _ := fixture(t)
			file(t, s.Root, "mod/go.mod", "module example.com\n\ngo 1.27.3\n")
			m.GoTests[0].Binary = binaryVariable
			m.GoTests[0].Run = "^TestAPrebuiltBinaryReports"
			s.env[binaryVariable], s.env[child] = binary, mode
			s.env["XML_OUTPUT_FILE"], s.env["GO_TEST_WRAP"] = "/must-not-overwrite.xml", "1"
			s.env["TEST_TOTAL_SHARDS"], s.env["TEST_SHARD_INDEX"] = "2", "1"
			s.env["TESTBRIDGE_TEST_ONLY"] = "TestNotSelected"
			// The package's TestMain moves into its own source directory unless this is set, and the
			// replay must run in the package directory the runner starts it in.
			s.env["LEGION_TEST_CHECKOUT"] = s.Root
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if goList(c) {
					return checker.Output{Text: goPackage + "\n"}
				}
				return checker.Capture(ctx, c)
			}
			got, err := s.checkGo(t.Context(), m, m.GoTests[0], "", m.Depths["ci"], false)
			want := verdict.Pass
			if mode == "fail" {
				want = verdict.Fail
			}
			if err != nil || got.Verdict.Status != want {
				t.Fatalf("replay %s: %+v, %v", mode, got, err)
			}
		})
	}
}

func TestABinaryVariableThatNamesNoExecutableIsNoResult(t *testing.T) {
	dir := t.TempDir()
	file(t, dir, "data", "")
	if err := os.Chmod(filepath.Join(dir, "data"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing.test")
	for _, tc := range []struct {
		name, variable, value, detail string
	}{
		{"missing", binaryVariable, missing, binaryVariable + ` names "` + missing + `", which is not a regular executable file`},
		{"directory", binaryVariable, dir, binaryVariable + ` names "` + dir + `", which is not a regular executable file`},
		{"not executable", binaryVariable, filepath.Join(dir, "data"), binaryVariable + ` names "` + filepath.Join(dir, "data") + `", which is not a regular executable file`},
		{"relative with no runfiles", binaryVariable, "_main/pkg/checks_test", binaryVariable + ` is the relative path "_main/pkg/checks_test", and neither RUNFILES_DIR nor TEST_SRCDIR is set`},
		{"missing test2json", test2jsonVariable, missing, test2jsonVariable + ` names "` + missing + `", which is not a regular executable file`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := prebuiltFixture(t)
			s.env[tc.variable] = tc.value
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				t.Errorf("ran %v for a binary that cannot run", c.Args)
				return checker.Output{Code: -1, Problem: "refused by the test"}
			}
			s.model(t.Context(), selected(m, "go-tests"), nil)
			rows := s.results.Rows
			if len(rows) != 1 || rows[0].Property != "agrees" || rows[0].Stage != "go-tests" || rows[0].Verdict.Status != verdict.NoResult || rows[0].Verdict.Detail != tc.detail || s.results.ExitCode() != 1 {
				t.Fatalf("rows %+v, want one NORESULT row with detail %q", rows, tc.detail)
			}
		})
	}
}

func TestAPrebuiltBinaryLeavesEachFaultBuildingItsPatchedTree(t *testing.T) {
	s, m, binary := prebuiltFixture(t)
	m.GoTests[0].Run = "^TestComparison$"
	f := faultPatch(t, s, "break-agreement", "source/logic.go", "baseline", "planted")
	f.Violates = "agrees"
	m.Faults = []manifest.Fault{f}
	var converted, built []checker.Command
	var source string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		switch {
		case c.Args[0] == "git":
			return checker.Capture(ctx, c)
		case goList(c):
			return checker.Output{Text: goPackage + "\n"}
		case slices.Contains(c.Args, binary):
			converted = append(converted, c)
			return checker.Output{Text: goEvents("TestComparison", "pass")}
		}
		built = append(built, c)
		data, err := os.ReadFile(filepath.Join(filepath.Dir(c.Dir), "source/logic.go"))
		if err != nil {
			t.Error(err)
		}
		source = string(data)
		return checker.Output{Text: goEvents("TestComparison", "fail")}
	}
	s.model(t.Context(), selected(m, "go-tests"), nil)
	if len(converted) != 1 || len(built) != 1 {
		t.Fatalf("the prebuilt binary ran %d times and go test %d times, want once each", len(converted), len(built))
	}
	fault := built[0]
	if source != "planted\n" || !slices.Equal(fault.Args[:2], []string{"go", "test"}) || !slices.Contains(fault.Args, "-json") || fault.Args[len(fault.Args)-1] != "./checks" {
		t.Fatalf("the fault ran %v in %s, whose source is %q, want go test -json of ./checks in the patched tree", fault.Args, fault.Dir, source)
	}
	rows := s.results.Rows
	if len(rows) != 2 || rows[0].Verdict.Status != verdict.Pass || rows[1].Fault != "break-agreement" || rows[1].Verdict.Status != verdict.Pass {
		t.Fatalf("rows %+v, want the unpatched PASS and the fault caught", rows)
	}
}
