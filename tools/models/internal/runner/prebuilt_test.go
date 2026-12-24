package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

const (
	binaryVariable = "MODELS_FIXTURE_TEST"
	faultVariable  = "MODELS_FIXTURE_FAULT_TEST"
)

func prebuiltFixture(t *testing.T) (*session, manifest.Model, string) {
	t.Helper()
	s, m, _ := fixture(t)
	refuseListing(t, s)
	file(t, s.Root, "mod/go.mod", "module example.com\n\ngo 1.27.3\n")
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

func refuseListing(t *testing.T, s *session) {
	s.Packages = func(_ context.Context, test manifest.GoTest) (map[string][]string, error) {
		t.Errorf("a prebuilt run asked the package lister for the packages %s compiles", test.Name)
		return nil, errors.New("refused by the test")
	}
}

func TestAPrebuiltBinaryReportsItsSelectedTests(t *testing.T) {
	const child = "MODELS_PREBUILT_CHILD"
	if mode := os.Getenv(child); mode != "" {
		if _, err := os.ReadFile("testdata/case"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat("main_test.go"); err != nil {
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
			refuseListing(t, s)
			file(t, s.Root, "mod/go.mod", "module example.com\n\ngo 1.27.3\n")
			m.GoTests[0].Binary = binaryVariable
			m.GoTests[0].Run = "^TestAPrebuiltBinaryReports"
			s.env[binaryVariable], s.env[child] = binary, mode
			s.env["XML_OUTPUT_FILE"], s.env["GO_TEST_WRAP"] = "/must-not-overwrite.xml", "1"
			s.env["TEST_TOTAL_SHARDS"], s.env["TEST_SHARD_INDEX"] = "2", "1"
			s.env["TESTBRIDGE_TEST_ONLY"] = "TestNotSelected"
			s.env["LEGION_TEST_CHECKOUT"] = s.Root
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if goList(c) {
					t.Errorf("the prebuilt replay ran %v", c.Args)
					return checker.Output{Code: 1, Problem: "refused by the test"}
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

func TestAPrebuiltRunTakesItsImportPathFromTheModuleLine(t *testing.T) {
	for _, tc := range []struct{ name, gomod, detail string }{
		{"quoted, with a comment", "module \"example.com\" // the checks' module\n\ngo 1.27.3\n", ""},
		{"no module line", "go 1.27.3\n", "mod/go.mod has no module line to give the prebuilt binary's import path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := prebuiltFixture(t)
			m.GoTests[0].Run = "^TestComparison$"
			file(t, s.Root, "mod/go.mod", tc.gomod)
			var ran []checker.Command
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				ran = append(ran, c)
				return checker.Output{Text: goEvents("TestComparison", "pass")}
			}
			s.model(t.Context(), selected(m, "go-tests"), nil)
			rows := s.results.Rows
			if len(rows) != 1 {
				t.Fatalf("rows %+v, want one", rows)
			}
			if tc.detail != "" {
				if len(ran) != 0 || rows[0].Verdict.Status != verdict.NoResult || rows[0].Verdict.Detail != tc.detail {
					t.Fatalf("ran %v, row %+v, want no command and NORESULT with detail %q", ran, rows[0], tc.detail)
				}
				return
			}
			if len(ran) != 1 || ran[0].Args[slices.Index(ran[0].Args, "-p")+1] != goPackage || rows[0].Verdict.Status != verdict.Pass {
				t.Fatalf("ran %v, row %+v, want only the binary, labelled %s, and PASS", ran, rows[0], goPackage)
			}
		})
	}
}

func faultBinaryFixture(t *testing.T) (*session, manifest.Model, string) {
	t.Helper()
	s, m, binary := prebuiltFixture(t)
	m.GoTests[0].Run = "^TestComparison$"
	f := faultPatch(t, s, "break-agreement", "source/logic.go", "baseline", "planted")
	f.Violates, f.Binary = "agrees", faultVariable
	m.Faults = []manifest.Fault{f}
	return s, m, binary
}

func TestAPrebuiltBinaryLeavesEachFaultBuildingItsPatchedTree(t *testing.T) {
	for _, tc := range []struct{ name, variable string }{{"no binary", ""}, {"empty variable", faultVariable}} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, binary := faultBinaryFixture(t)
			m.Faults[0].Binary = tc.variable
			s.env[faultVariable] = ""
			var converted, built, listed []checker.Command
			var listings int
			s.Packages = func(context.Context, manifest.GoTest) (map[string][]string, error) {
				listings++
				return map[string][]string{"mod/checks": nil}, nil
			}
			var source string
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				switch {
				case c.Args[0] == "git":
					return checker.Capture(ctx, c)
				case goList(c):
					listed = append(listed, c)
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
			if len(listed) != 1 || listed[0].Dir != fault.Dir {
				t.Fatalf("go list ran %v, want it only for the fault's go test in %s", listed, fault.Dir)
			}
			if listings != 1 {
				t.Fatalf("the package lister ran %d times, want once, for the fault's go test", listings)
			}
			rows := s.results.Rows
			if len(rows) != 2 || rows[0].Verdict.Status != verdict.Pass || rows[1].Fault != "break-agreement" || rows[1].Verdict.Status != verdict.Pass {
				t.Fatalf("rows %+v, want the unpatched PASS and the fault caught", rows)
			}
		})
	}
}

func TestAFaultsPrebuiltBinaryReplaysItsPatchedTree(t *testing.T) {
	for _, tc := range []struct {
		replay, fault string
		exit          int
	}{{"pass", verdict.Fail, 1}, {"fail", verdict.Pass, 0}} {
		t.Run("replay "+tc.replay, func(t *testing.T) {
			s, m, binary := faultBinaryFixture(t)
			dir := t.TempDir()
			file(t, dir, "fault.test", "")
			faultBinary := filepath.Join(dir, "fault.test")
			s.env[faultVariable] = faultBinary
			var unpatched, faulted []checker.Command
			var source string
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				switch {
				case c.Args[0] == "git":
					return checker.Capture(ctx, c)
				case slices.Contains(c.Args, binary):
					unpatched = append(unpatched, c)
					return checker.Output{Text: goEvents("TestComparison", "pass")}
				case slices.Contains(c.Args, faultBinary):
					faulted = append(faulted, c)
					data, err := os.ReadFile(filepath.Join(c.Dir, "..", "..", "source/logic.go"))
					if err != nil {
						t.Error(err)
					}
					source = string(data)
					return checker.Output{Text: goEvents("TestComparison", tc.replay)}
				}
				t.Errorf("ran %v, want only the two prebuilt binaries", c.Args)
				return checker.Output{Code: 1, Problem: "refused by the test"}
			}
			s.model(t.Context(), selected(m, "go-tests"), nil)
			if len(unpatched) != 1 || len(faulted) != 1 {
				t.Fatalf("the unpatched binary ran %d times and the fault's %d times, want once each", len(unpatched), len(faulted))
			}
			fault := faulted[0]
			if source != "planted\n" || filepath.Base(fault.Dir) != "checks" || fault.Dir == unpatched[0].Dir || fault.Args[slices.Index(fault.Args, "-p")+1] != goPackage {
				t.Fatalf("the fault ran %v in %s, whose source is %q, want the fault's binary labelled %s in the patched tree's package", fault.Args, fault.Dir, source, goPackage)
			}
			rows := s.results.Rows
			if len(rows) != 2 || rows[0].Verdict.Status != verdict.Pass || rows[1].Fault != "break-agreement" || rows[1].Verdict.Status != tc.fault || s.results.ExitCode() != tc.exit {
				t.Fatalf("rows %+v, exit %d, want the unpatched PASS, the fault %s and exit %d", rows, s.results.ExitCode(), tc.fault, tc.exit)
			}
		})
	}
}

func TestAFaultBinaryVariableThatNamesNoExecutableIsNoResult(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.test")
	for _, tc := range []struct{ name, value, detail string }{
		{"missing", missing, faultVariable + ` names "` + missing + `", which is not a regular executable file`},
		{"relative with no runfiles", "_main/pkg/fault_test", faultVariable + ` is the relative path "_main/pkg/fault_test", and neither RUNFILES_DIR nor TEST_SRCDIR is set`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, binary := faultBinaryFixture(t)
			s.env[faultVariable] = tc.value
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				if !slices.Contains(c.Args, binary) {
					t.Errorf("ran %v for a fault binary that cannot run", c.Args)
				}
				return checker.Output{Text: goEvents("TestComparison", "pass")}
			}
			s.model(t.Context(), selected(m, "go-tests"), nil)
			rows := s.results.Rows
			if len(rows) != 2 || rows[0].Verdict.Status != verdict.Pass || rows[1].Fault != "break-agreement" || rows[1].Verdict.Status != verdict.NoResult || rows[1].Verdict.Detail != tc.detail || s.results.ExitCode() != 1 {
				t.Fatalf("rows %+v, want the unpatched PASS and the fault NORESULT with detail %q", rows, tc.detail)
			}
		})
	}
}
