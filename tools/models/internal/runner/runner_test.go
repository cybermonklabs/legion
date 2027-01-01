package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/report"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

func file(t *testing.T, root, name, contents string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o700); err != nil {
		t.Fatal(err)
	}
}

const goPackage = "example.com/checks"

func goEvents(name, action string) string {
	test := func(action string) map[string]string {
		return map[string]string{"Action": action, "Test": name, "Package": goPackage}
	}
	frame := test("output")
	frame["OutputType"], frame["Output"] = "frame", "--- "+strings.ToUpper(action)+": "+name+" (0.00s)\n"
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	for _, e := range []map[string]string{{"Action": "start", "Package": goPackage}, test("run"), frame, test(action), {"Action": action, "Package": goPackage}} {
		_ = enc.Encode(e)
	}
	return out.String()
}

func fixture(t *testing.T) (*session, manifest.Model, *bytes.Buffer) {
	t.Helper()
	root, work := t.TempDir(), t.TempDir()
	var stdout bytes.Buffer
	s := &session{Runner: Runner{Root: root, Stdout: &stdout, Stderr: io.Discard}, work: work, options: Options{Depth: "ci"}, env: checker.Environment()}
	withFakeServers(t, s)
	m := manifest.Model{ID: "fixture", Kind: "quint", Dir: "model", Code: []string{"source/logic.go"},
		Inputs:     []manifest.Input{{Use: "go-test-data", Depth: "ci", Path: "fixed/data.json"}},
		GoTests:    []manifest.GoTest{{Name: "comparison", Module: "mod", Package: "./checks", Run: "TestComp", Tags: []string{"linux_model", "lean"}}},
		Properties: []manifest.Property{{Name: "agrees", Kind: "hold", GoTest: "comparison"}}, Depths: map[string]manifest.Depth{"ci": {}, "deep": {}},
	}
	for _, name := range []string{"model/model.qnt", "model/README.md", "source/logic.go", "fixed/data.json", "mod/go.sum", "mod/checks/main_test.go", "mod/checks/testdata/case", "mod/library/dep.go", "mod/library/embed/file.txt", "mod/unrelated/unused.go", ".bazelversion"} {
		file(t, root, name, "")
	}
	file(t, root, "mod/go.mod", "go 1.27.3\n")
	s.Packages = func(context.Context, manifest.GoTest) (map[string][]string, error) {
		return map[string][]string{"mod/checks": nil, "mod/library": {"embed/file.txt"}}, nil
	}
	return s, m, &stdout
}

func TestGoTestCannotStart(t *testing.T) {
	s, m, _ := fixture(t)
	s.Capture = func(context.Context, checker.Command) checker.Output {
		return checker.Output{Code: -1, Problem: "go not found"}
	}
	s.Packages = (&selection.Packages{Root: s.Root, Run: s.Capture}).List
	s.model(t.Context(), selection.Model{Model: m, Stages: []string{"go-tests"}}, nil)
	rows := s.results.Rows
	if len(rows) != 1 || rows[0].Property != "agrees" || rows[0].Stage != "go-tests" || rows[0].Verdict.Status != verdict.NoResult || !strings.Contains(rows[0].Verdict.Detail, "go not found") || rows[0].Elapsed != nil {
		t.Fatalf("%+v", rows)
	}
}

func TestDeclaredGoTestBinaryKeepsTheManifestVerdictAndEvents(t *testing.T) {
	for _, tc := range []struct {
		name, ran string
		want      string
	}{
		{"selected test ran", "TestComparison", verdict.Pass},
		{"different test ran", "TestSomethingElse", verdict.NoResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := fixture(t)
			m.GoTests[0].Run, m.GoTests[0].Tags, m.GoTests[0].Parallel = "^TestComparison$", nil, 3
			s.options.Report = filepath.Join(t.TempDir(), "report.jsonl")
			s.env["TEST_SRCDIR"] = s.work
			s.env["MODELS_GO_TEST_BINARY"] = `{"model":"fixture","module":"mod","package":"checks","import_path":"example.com/checks","binary":"_main/checks.test","test2json":"_main/test2json"}`
			s.env["GO_TEST_RUN_FROM_BAZEL"] = "1"
			s.env["TESTBRIDGE_TEST_ONLY"] = "TestSomethingElse"
			s.env["TEST_TOTAL_SHARDS"] = "2"
			calls := 0
			s.Packages = func(context.Context, manifest.GoTest) (map[string][]string, error) {
				t.Fatal("declared executable must not load or build the source packages")
				return nil, nil
			}
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				calls++
				want := []string{filepath.Join(s.work, "_main/test2json"), "-t", "-p", goPackage,
					filepath.Join(s.work, "_main/checks.test"), "-test.v=test2json", "-test.count=1", "-test.paniconexit0",
					"-test.run=^TestComparison$", "-test.parallel=3"}
				if !slices.Equal(c.Args, want) || c.Dir != filepath.Join(s.Root, "mod/checks") ||
					c.Env["MODELS_DEPTH"] != "ci" || c.Env["LEGION_MODEL_INPUTS"] != filepath.Join(s.Root, "fixed/data.json") {
					t.Fatalf("unexpected declared executable command: %v in %s", c.Args, c.Dir)
				}
				if c.Env["GO_TEST_WRAP"] != "0" || c.Env["GO_TEST_RUN_FROM_BAZEL"] != "" ||
					c.Env["TESTBRIDGE_TEST_ONLY"] != "" || c.Env["TEST_TOTAL_SHARDS"] != "" {
					t.Fatal("the outer Bazel test's filters or wrapper reached the replay")
				}
				return checker.Output{Text: goEvents(tc.ran, "pass")}
			}
			s.model(t.Context(), selected(m, "go-tests"), nil)
			rows := s.results.Rows
			if calls != 1 || len(rows) != 1 || rows[0].Property != "agrees" || rows[0].Verdict.Status != tc.want {
				t.Fatalf("after %d commands, rows %+v, want property agrees with %s", calls, rows, tc.want)
			}
			if !strings.Contains(strings.Join(s.results.GoEvents, "\n"), tc.ran) {
				t.Fatalf("report lost the Go test events: %v", s.results.GoEvents)
			}
		})
	}
}

const declaredChild = "MODELS_DECLARED_BINARY_CHILD"

func TestDeclaredBinaryChild(t *testing.T) {
	if os.Getenv(declaredChild) == "" {
		t.Fatal("runs only as the declared test executable of the declared fault tests")
	}
	if filepath.Base(os.Args[0]) != "checks.test" {
		t.Fatal("planted model disagreement")
	}
}

const test2jsonEnv = "TEST2JSON_RLOCATION"

var goTest2JSON = sync.OnceValue(func() checker.Output {
	return checker.Capture(context.Background(), checker.Command{Args: []string{"go", "tool", "-n", "test2json"}, SplitStderr: true})
})

func test2jsonPath(t *testing.T) string {
	t.Helper()
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		runfile := os.Getenv(test2jsonEnv)
		if runfile == "" {
			t.Fatalf("%s is unset under Bazel: the target holds //bazel/go:test2json in its data and names its rlocationpath in %s", test2jsonEnv, test2jsonEnv)
		}
		return filepath.Join(srcdir, runfile)
	}
	out := goTest2JSON()
	path := strings.TrimSpace(out.Text)
	if out.Incomplete() || out.Code != 0 || !filepath.IsAbs(path) {
		t.Fatalf("go tool -n test2json: %+v", out)
	}
	return path
}

func goTestDeclaration(faults map[string]string) map[string]any {
	declaration := map[string]any{"model": "fixture", "module": "mod", "package": "checks", "import_path": goPackage,
		"binary": "_main/checks.test", "test2json": "_main/test2json"}
	if faults != nil {
		declaration["faults"] = faults
	}
	return declaration
}

func declaredFaultFixture(t *testing.T, declaration map[string]any) (*session, manifest.Model, *[]checker.Command) {
	t.Helper()
	s, m, _ := fixture(t)
	m.GoTests[0].Run, m.GoTests[0].Tags = "^TestDeclaredBinaryChild$", nil
	f := faultPatch(t, s, "break-agreement", "source/logic.go", "baseline", "planted")
	f.Violates = "agrees"
	m.Faults = []manifest.Fault{f}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runfiles := filepath.Join(s.work, "_main")
	if err := os.MkdirAll(runfiles, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"checks.test": exe, "fault.test": exe, "other.test": exe, "test2json": test2jsonPath(t)} {
		if err := os.Symlink(target, filepath.Join(runfiles, name)); err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.Marshal(declaration)
	if err != nil {
		t.Fatal(err)
	}
	s.env["TEST_SRCDIR"], s.env[declaredChild], s.env["LEGION_TEST_CHECKOUT"] = s.work, "1", s.Root
	s.env["MODELS_GO_TEST_BINARY"] = string(data)
	s.Packages = func(_ context.Context, test manifest.GoTest) (map[string][]string, error) {
		t.Errorf("a declared executable loaded the packages of %s", test.Name)
		return nil, errors.New("refused by the test")
	}
	var ran []checker.Command
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		ran = append(ran, c)
		return checker.Capture(ctx, c)
	}
	return s, m, &ran
}

func TestANamedFaultRunsItsDeclaredExecutable(t *testing.T) {
	for _, tc := range []struct {
		name, binary, fault string
		exit                int
	}{
		{"the fault's executable fails, so the fault is caught", "_main/fault.test", verdict.Pass, 0},
		{"control: the unpatched executable passes, so the fault escapes", "_main/checks.test", verdict.Fail, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, ran := declaredFaultFixture(t, goTestDeclaration(map[string]string{"break-agreement": tc.binary}))
			file(t, s.work, "_main/wrapper.sh", "#!/bin/sh\nexec \"$@\"\n")
			s.env["LEGION_MODELS_GO_EXEC"] = "_main/wrapper.sh"
			s.options.Report = filepath.Join(t.TempDir(), "report.jsonl")
			s.model(t.Context(), selected(m, "go-tests"), nil)
			rows := s.results.Rows
			if len(rows) != 2 || rows[0].Verdict.Status != verdict.Pass || rows[1].Fault != "break-agreement" ||
				rows[1].Verdict.Status != tc.fault || s.results.ExitCode() != tc.exit {
				t.Fatalf("rows %+v, exit %d, want the unpatched PASS, the fault %s and exit %d", rows, s.results.ExitCode(), tc.fault, tc.exit)
			}
			command := func(executable ...string) []string {
				args := []string{filepath.Join(s.work, "_main/test2json"), "-t", "-p", goPackage}
				for _, path := range executable {
					args = append(args, filepath.Join(s.work, path))
				}
				return append(args, "-test.v=test2json", "-test.count=1", "-test.paniconexit0", "-test.run=^TestDeclaredBinaryChild$")
			}
			if len(*ran) != 2 || !slices.Equal((*ran)[0].Args, command("_main/wrapper.sh", "_main/checks.test")) ||
				!slices.Equal((*ran)[1].Args, command(tc.binary)) || (*ran)[1].Dir != filepath.Join(s.Root, "mod/checks") {
				t.Fatalf("ran %+v, want the unpatched executable in the case wrapper and then %v, without it, in %s", *ran, command(tc.binary), filepath.Join(s.Root, "mod/checks"))
			}
			alone := s.goFault(t.Context(), m, m.Faults[0], m.GoTests[0], "", "", m.Depths["ci"], rows[0])
			starts := strings.Count(strings.Join(s.results.GoEvents, "\n"), `"Action":"start"`)
			if len(*ran) != 3 || len(alone) != 1 || alone[0].Verdict.Status != tc.fault || starts != 1 {
				t.Fatalf("with the fault checked again outside the model's lanes, %d commands ran, the check answered %+v and the report holds the events of %d test runs; want 3, the fault %s and the unpatched run's alone",
					len(*ran), alone, starts, tc.fault)
			}
		})
	}
}

func TestALeanModelsFaultBuildsFromSourceThoughItsDeclarationMapsIt(t *testing.T) {
	for _, tc := range []struct {
		name, target, fault, detail string
		built                       int
	}{
		{"a patch of the Go code", "source/logic.go", verdict.Pass, "", 1},
		{"a patch of the Lean model", "model/Fault.lean", verdict.Pass, "", 1},
		{"a patch of Lean source that the depth leaves out", "shared/Deep.lean", verdict.NoResult, "inactive Lean source shared/Deep.lean", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := declaredFaultFixture(t, goTestDeclaration(map[string]string{"break-agreement": "_main/fault.test"}))
			m.Kind, m.Lean = "lean", manifest.Lean{Exe: "airlock-model", Proofs: "Proofs.lean", ExeEnv: "MODEL_EXE"}
			file(t, s.Root, "model/lean-toolchain", "leanprover/lean4:test\n")
			file(t, s.Root, "model/Fault.lean", "baseline\n")
			s.PrepareLean = func(context.Context, checker.Env, string) error { return nil }
			f := faultPatch(t, s, "break-agreement", tc.target, "baseline", "planted")
			f.Violates = "agrees"
			m.Faults, m.Inputs = []manifest.Fault{f}, append(m.Inputs, manifest.Input{Use: "lean-source", Depth: "deep", Path: "shared/Deep.lean"})
			runs := answerSourceBuilds(t, s)
			answer := s.Capture
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				out := answer(ctx, c)
				if c.Args[0] != "go" || c.Args[1] != "test" || slices.Contains(c.Args, "-list") {
					return out
				}
				model, err := os.ReadFile(filepath.Join(filepath.Dir(c.Env["MODEL_EXE"]), "../../../Fault.lean"))
				if err != nil {
					t.Error(err)
				}
				if string(model) != "baseline\n" {
					out.Text = goEvents("TestDeclaredBinaryChild", "fail")
				}
				return out
			}
			s.model(t.Context(), selected(m, "go-tests"), nil)
			rows := s.results.Rows
			if len(runs.declared) != 1 || len(runs.built) != tc.built || len(rows) != 2 || rows[0].Verdict.Status != verdict.Pass ||
				rows[1].Verdict.Status != tc.fault || !strings.Contains(rows[1].Verdict.Detail, tc.detail) {
				t.Fatalf("declared %+v, built %+v, rows %+v, want the unpatched PASS declared, %d built and the fault %s", runs.declared, runs.built, rows, tc.built, tc.fault)
			}
		})
	}
}

func TestDeclaredFaultsRefuseAnUnknownFaultAndAPathOutsideTheRunfiles(t *testing.T) {
	outside := `MODELS_GO_TEST_BINARY must name the test executable of the fault "break-agreement" relative to the absolute TEST_SRCDIR`
	for _, tc := range []struct {
		name   string
		faults map[string]string
		detail string
	}{
		{"unknown fault", map[string]string{"no-such-fault": "_main/fault.test"},
			`MODELS_GO_TEST_BINARY maps the fault "no-such-fault", but fixture has no such fault on a property that a Go test of the package checks checks`},
		{"fault of a property no Go test checks", map[string]string{"break-mutex": "_main/fault.test"},
			`MODELS_GO_TEST_BINARY maps the fault "break-mutex", but fixture has no such fault on a property that a Go test of the package checks checks`},
		{"path above the runfiles", map[string]string{"break-agreement": "../fault.test"}, outside},
		{"absolute path", map[string]string{"break-agreement": "/bin/true"}, outside},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, ran := declaredFaultFixture(t, goTestDeclaration(tc.faults))
			m.Properties = append(m.Properties, manifest.Property{Name: "mutex", Kind: "hold"})
			m.Faults = append(m.Faults, manifest.Fault{Name: "break-mutex", Violates: "mutex"})
			s.model(t.Context(), selected(m, "go-tests"), nil)
			rows := s.results.Rows
			property := slices.IndexFunc(rows, func(r report.Row) bool { return r.Property == "agrees" && r.Fault == "" })
			fault := slices.IndexFunc(rows, func(r report.Row) bool { return r.Fault == "break-agreement" })
			if len(*ran) != 0 || property < 0 || rows[property].Verdict.Status != verdict.NoResult || rows[property].Verdict.Detail != tc.detail ||
				fault < 0 || rows[fault].Verdict.Status != verdict.NoResult || rows[fault].Verdict.Detail != unpatched || s.results.ExitCode() != 1 {
				t.Fatalf("ran %+v, rows %+v, want no command, agrees NORESULT with detail %q and the fault NORESULT", *ran, rows, tc.detail)
			}
		})
	}
}

type sourceRuns struct {
	declared, listed, built []checker.Command
	sources                 []string
}

func answerSourceBuilds(t *testing.T, s *session) *sourceRuns {
	t.Helper()
	s.Packages = func(context.Context, manifest.GoTest) (map[string][]string, error) {
		return map[string][]string{"mod/checks": nil}, nil
	}
	test2json := filepath.Join(s.work, "_main/test2json")
	runs := &sourceRuns{}
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		switch {
		case c.Args[0] == test2json:
			runs.declared = append(runs.declared, c)
		case slices.Equal(c.Args, []string{"lake", "build"}):
			return lakeOutput(t, c)
		case c.Args[0] == "go" && c.Args[1] == "test" && slices.Contains(c.Args, "-list"):
			runs.listed = append(runs.listed, c)
			return checker.Output{Text: "TestDeclaredBinaryChild\nok  \t" + goPackage + "\t0.001s\n"}
		case c.Args[0] == "go" && c.Args[1] == "list":
			return checker.Output{Text: goPackage + "\n"}
		case c.Args[0] == "go" && c.Args[1] == "test":
			data, err := os.ReadFile(filepath.Join(filepath.Dir(c.Dir), "source/logic.go"))
			if err != nil {
				t.Error(err)
			}
			runs.built, runs.sources = append(runs.built, c), append(runs.sources, string(data))
			if string(data) == "baseline\n" {
				return checker.Output{Text: goEvents("TestDeclaredBinaryChild", "pass")}
			}
			return checker.Output{Text: goEvents("TestDeclaredBinaryChild", "fail")}
		}
		return checker.Capture(ctx, c)
	}
	return runs
}

func withOtherGoFault(t *testing.T, s *session, m manifest.Model) manifest.Model {
	t.Helper()
	other := faultPatch(t, s, "break-other", "source/logic.go", "baseline", "other")
	other.Violates = "agrees"
	m.Faults = append(m.Faults, other)
	return m
}

func TestWithNoFaultsObjectEachFaultBuildsItsPatchedTree(t *testing.T) {
	s, m, _ := declaredFaultFixture(t, goTestDeclaration(nil))
	m = withOtherGoFault(t, s, m)
	runs := answerSourceBuilds(t, s)
	s.model(t.Context(), selected(m, "go-tests"), nil)
	rows := s.results.Rows
	if len(rows) != 3 || rows[0].Verdict.Status != verdict.Pass || rows[1].Fault != "break-agreement" || rows[1].Verdict.Status != verdict.Pass ||
		rows[2].Fault != "break-other" || rows[2].Verdict.Status != verdict.Pass || s.results.ExitCode() != 0 {
		t.Fatalf("rows %+v, exit %d, want the unpatched PASS and both faults caught", rows, s.results.ExitCode())
	}
	if len(runs.declared) != 1 || runs.declared[0].Args[4] != filepath.Join(s.work, "_main/checks.test") {
		t.Fatalf("declared executables ran %+v, want the unpatched one alone", runs.declared)
	}
	if len(runs.built) != 2 || !slices.Equal(runs.sources, []string{"planted\n", "other\n"}) || slices.ContainsFunc(runs.built, func(c checker.Command) bool {
		return !slices.Contains(c.Args, "-json") || c.Args[len(c.Args)-1] != "./checks"
	}) {
		t.Fatalf("go test ran %+v in trees whose sources are %q, want go test -json of ./checks in each fault's patched tree", runs.built, runs.sources)
	}
}

func TestDeclaredFaultsRefuseAGoFaultTheyLeaveOut(t *testing.T) {
	leftOut := func(fault string) string {
		return `MODELS_GO_TEST_BINARY has a faults object that leaves out the fault "` + fault +
			`", on a property that a Go test of the package checks checks, so that fault would build its patched tree within the step's deadline`
	}
	for _, tc := range []struct {
		name   string
		faults map[string]string
		detail string
	}{
		{"a Go fault the object leaves out", map[string]string{"break-agreement": "_main/fault.test"}, leftOut("break-other")},
		{"an empty object", map[string]string{}, leftOut("break-agreement")},
		{"control: the object maps every Go fault", map[string]string{"break-agreement": "_main/fault.test", "break-other": "_main/other.test"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, ran := declaredFaultFixture(t, goTestDeclaration(tc.faults))
			m = withOtherGoFault(t, s, m)
			s.model(t.Context(), selected(m, "go-tests"), nil)
			rows := s.results.Rows
			if tc.detail == "" {
				if len(*ran) != 3 || len(rows) != 3 || rows[0].Verdict.Status != verdict.Pass || rows[1].Verdict.Status != verdict.Pass ||
					rows[2].Verdict.Status != verdict.Pass || s.results.ExitCode() != 0 {
					t.Fatalf("ran %+v, rows %+v, want three declared runs, the unpatched PASS and both faults caught", *ran, rows)
				}
				return
			}
			if len(*ran) != 0 || len(rows) != 3 || rows[0].Verdict.Status != verdict.NoResult || rows[0].Verdict.Detail != tc.detail ||
				rows[1].Verdict.Detail != unpatched || rows[2].Verdict.Detail != unpatched || s.results.ExitCode() != 1 {
				t.Fatalf("ran %+v, rows %+v, want no command, agrees NORESULT with detail %q and each fault NORESULT", *ran, rows, tc.detail)
			}
		})
	}
}

func TestDeclaredFaultsRefuseTwoFaultsOfOneExecutable(t *testing.T) {
	t.Parallel()
	const shared = `MODELS_GO_TEST_BINARY maps the faults "break-agreement" and "break-other" to one test executable, "_main/fault.test", which is built from the patch of one of them at most`
	for _, tc := range []struct{ name, other string }{
		{"one path", "_main/fault.test"},
		{"one path written two ways", "_main/./fault.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, ran := declaredFaultFixture(t, goTestDeclaration(map[string]string{"break-agreement": "_main/fault.test", "break-other": tc.other}))
			m = withOtherGoFault(t, s, m)
			s.model(t.Context(), selected(m, "go-tests"), nil)
			rows := s.results.Rows
			if len(*ran) != 0 || len(rows) != 3 || rows[0].Verdict.Status != verdict.NoResult || rows[0].Verdict.Detail != shared ||
				rows[1].Verdict.Detail != unpatched || rows[2].Verdict.Detail != unpatched || s.results.ExitCode() != 1 {
				t.Fatalf("ran %+v, rows %+v, want no command, agrees NORESULT with detail %q and each fault NORESULT", *ran, rows, shared)
			}
		})
	}
}

func TestDeclaredFaultsAreCheckedAgainstThePropertiesARunLeavesOut(t *testing.T) {
	t.Parallel()
	both := map[string]string{"break-agreement": "_main/fault.test", "break-other": "_main/other.test"}
	leftOut := `MODELS_GO_TEST_BINARY has a faults object that leaves out the fault "break-other", on a property that a Go test of the package checks checks, so that fault would build its patched tree within the step's deadline`
	for _, run := range []struct {
		name               string
		depths, properties []string
		leg                string
	}{
		{"--property leaves it out", nil, []string{"agrees"}, ""},
		{"the depth leaves it out", []string{"deep"}, nil, ""},
		{"a leg leaves it out", nil, nil, "go-tests"},
	} {
		for _, tc := range []struct {
			name   string
			faults map[string]string
			detail string
		}{
			{"the object maps its fault", both, ""},
			{"the object leaves out its fault", map[string]string{"break-agreement": "_main/fault.test"}, leftOut},
		} {
			t.Run(run.name+"/"+tc.name, func(t *testing.T) {
				s, m, ran := declaredFaultFixture(t, goTestDeclaration(tc.faults))
				m = withOtherGoFault(t, s, m)
				m.Properties = append(m.Properties, manifest.Property{Name: "alsoAgrees", Kind: "hold", GoTest: "comparison", Depths: run.depths})
				m.Faults[1].Violates = "alsoAgrees"
				stages := []string{"go-tests"}
				if run.leg != "" {
					depth := m.Depths["ci"]
					depth.Legs = []manifest.Leg{{Name: run.leg, Stages: stages, Properties: []string{"agrees"}}}
					m.Depths, stages = map[string]manifest.Depth{"ci": depth}, nil
				}
				models, err := selection.Select(t.Context(), s.Root, []manifest.Model{m},
					selection.Options{Models: []string{m.ID}, Properties: run.properties, Depth: "ci", Leg: run.leg, Stages: stages, Jobs: 1}, nil, io.Discard)
				if err != nil {
					t.Fatal(err)
				}
				s.model(t.Context(), models[0], nil)
				rows := s.results.Rows
				if len(rows) != 2 || rows[0].Property != "agrees" || rows[1].Fault != "break-agreement" {
					t.Fatalf("rows %+v, want agrees and its fault alone", rows)
				}
				if tc.detail == "" {
					if len(*ran) != 2 || rows[0].Verdict.Status != verdict.Pass || rows[1].Verdict.Status != verdict.Pass || s.results.ExitCode() != 0 {
						t.Fatalf("ran %+v, rows %+v, want two declared runs, the unpatched PASS and the fault caught", *ran, rows)
					}
					return
				}
				if len(*ran) != 0 || rows[0].Verdict.Status != verdict.NoResult || rows[0].Verdict.Detail != tc.detail ||
					rows[1].Verdict.Detail != unpatched || s.results.ExitCode() != 1 {
					t.Fatalf("ran %+v, rows %+v, want no command, agrees NORESULT with detail %q and its fault NORESULT", *ran, rows, tc.detail)
				}
			})
		}
	}
}

func checkDeclaredFaultRows(t *testing.T, s *session, runs *sourceRuns, detail string, declared, built int) {
	t.Helper()
	rows := s.results.Rows
	if detail != "" {
		if len(runs.declared) != declared || len(runs.listed) != 0 || len(runs.built) != built || len(rows) != 2 ||
			rows[0].Verdict.Status != verdict.NoResult || rows[0].Verdict.Detail != detail || rows[1].Verdict.Detail != unpatched || s.results.ExitCode() != 1 {
			t.Fatalf("ran %+v, %+v and %+v, rows %+v, want %d runs of the declared executables, no listing, %d source builds, agrees NORESULT with detail %q and the fault NORESULT",
				runs.declared, runs.listed, runs.built, rows, declared, built, detail)
		}
		return
	}
	if len(runs.declared) != declared || len(runs.built) != built || len(rows) != 2 || rows[0].Verdict.Status != verdict.Pass ||
		rows[1].Verdict.Status != verdict.Pass || s.results.ExitCode() != 0 {
		t.Fatalf("ran %+v and %+v, rows %+v, want %d runs of the declared executables, %d source builds, the unpatched PASS and the fault caught",
			runs.declared, runs.built, rows, declared, built)
	}
}

func TestDeclaredFaultsMustNameAGoTestOfTheirModel(t *testing.T) {
	named := func(model, module, pkg string) string {
		return `MODELS_GO_TEST_BINARY declares the model "` + model + `", the module "` + module + `" and the package "` + pkg +
			`", which name no Go test of fixture, so none of the executables its faults object maps would run`
	}
	agreement := map[string]string{"break-agreement": "_main/fault.test"}
	for _, tc := range []struct {
		name, key, value string
		faults           map[string]string
		detail           string
		declared, built  int
	}{
		{"another model", "model", "other", agreement, named("other", "mod", "checks"), 0, 0},
		{"a module written otherwise", "module", "mod/", agreement, named("fixture", "mod/", "checks"), 0, 0},
		{"another package", "package", "library", map[string]string{}, named("fixture", "mod", "library"), 0, 0},
		{"control: the package cleans to the Go test's", "package", "./checks/", agreement, "", 2, 0},
		{"control: another model with no faults object builds from source", "model", "other", nil, "", 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			declaration := goTestDeclaration(tc.faults)
			declaration[tc.key] = tc.value
			s, m, _ := declaredFaultFixture(t, declaration)
			runs := answerSourceBuilds(t, s)
			s.model(t.Context(), selected(m, "go-tests"), nil)
			checkDeclaredFaultRows(t, s, runs, tc.detail, tc.declared, tc.built)
		})
	}
}

func TestDeclaredFaultsAreRefusedForAGoTestThatBuildsFromSource(t *testing.T) {
	agreement := map[string]string{"break-agreement": "_main/fault.test"}
	for _, shape := range []struct {
		name  string
		apply func(*testing.T, *session, *manifest.Model)
	}{
		{"a tagged Go test", func(_ *testing.T, _ *session, m *manifest.Model) { m.GoTests[0].Tags = []string{"linux_model"} }},
		{"a Go test whose run is not literal", func(_ *testing.T, _ *session, m *manifest.Model) { m.GoTests[0].Run = "^TestDeclaredBinary" }},
		{"a fuzz target of a Lean model", func(t *testing.T, s *session, m *manifest.Model) {
			m.Kind, m.Lean = "lean", manifest.Lean{Exe: "airlock-model", Proofs: "Proofs.lean", ExeEnv: "MODEL_EXE"}
			m.GoTests[0].Fuzz = "FuzzDeclaredBinaryChild"
			file(t, s.Root, "model/lean-toolchain", "leanprover/lean4:test\n")
			s.PrepareLean = func(context.Context, checker.Env, string) error { return nil }
		}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			for _, tc := range []struct {
				name, model string
				faults      map[string]string
				detail      string
				built       int
			}{
				{"an unknown fault", "fixture", map[string]string{"no-such-fault": "_main/fault.test"},
					`MODELS_GO_TEST_BINARY maps the fault "no-such-fault", but fixture has no such fault on a property that a Go test of the package checks checks`, 0},
				{"another model", "other", agreement,
					`MODELS_GO_TEST_BINARY declares the model "other", the module "mod" and the package "checks", which name no Go test of fixture, so none of the executables its faults object maps would run`, 0},
				{"control: a valid faults object builds from source", "fixture", agreement, "", 2},
			} {
				t.Run(tc.name, func(t *testing.T) {
					declaration := goTestDeclaration(tc.faults)
					declaration["model"] = tc.model
					s, m, _ := declaredFaultFixture(t, declaration)
					runs := answerSourceBuilds(t, s)
					shape.apply(t, s, &m)
					s.model(t.Context(), selected(m, "go-tests"), nil)
					checkDeclaredFaultRows(t, s, runs, tc.detail, 0, tc.built)
				})
			}
		})
	}
}

func TestAMalformedDeclarationRefusesATaggedGoTest(t *testing.T) {
	s, m, _ := declaredFaultFixture(t, goTestDeclaration(nil))
	m.GoTests[0].Tags = []string{"linux_model"}
	s.env["MODELS_GO_TEST_BINARY"] = `{"model":"fixture"`
	runs := answerSourceBuilds(t, s)
	s.model(t.Context(), selected(m, "go-tests"), nil)
	checkDeclaredFaultRows(t, s, runs, "MODELS_GO_TEST_BINARY: unexpected end of JSON input", 0, 0)
}

func TestDeclaredGoTestBinaryRunsOnlyForTheTagsItWasBuiltWith(t *testing.T) {
	for _, tc := range []struct {
		name, binaryTags string
		testTags         []string
		declared         bool
	}{
		{"the test's tags in another order", `,"tags":["testhooks","e2e"]`, []string{"e2e", "testhooks"}, true},
		{"no tags for a tagged test", ``, []string{"testhooks"}, false},
		{"fewer tags than the test's", `,"tags":["testhooks"]`, []string{"testhooks", "e2e"}, false},
		{"more tags than the test's", `,"tags":["e2e","testhooks"]`, []string{"testhooks"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := fixture(t)
			m.GoTests[0].Run, m.GoTests[0].Tags = "^TestComparison$", tc.testTags
			s.env["TEST_SRCDIR"] = s.work
			s.env["MODELS_GO_TEST_BINARY"] = `{"model":"fixture","module":"mod","package":"checks","import_path":"example.com/checks","binary":"_main/checks.test","test2json":"_main/test2json"` + tc.binaryTags + `}`
			loaded, ranBinary := false, false
			s.Packages = func(context.Context, manifest.GoTest) (map[string][]string, error) {
				loaded = true
				return nil, errors.New("the source build is not under test")
			}
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				if len(c.Args) > 0 && c.Args[0] == filepath.Join(s.work, "_main/test2json") {
					ranBinary = true
					return checker.Output{Text: goEvents("TestComparison", "pass")}
				}
				return checker.Output{Code: -1, Problem: "the source build is not under test"}
			}
			s.model(t.Context(), selected(m, "go-tests"), nil)
			if ranBinary != tc.declared || loaded == tc.declared {
				t.Fatalf("ran the declared binary: %v, loaded the source packages: %v; want the declared binary: %v", ranBinary, loaded, tc.declared)
			}
		})
	}
}

func TestInterruptDuringGoTestRecordsNoGoRow(t *testing.T) {
	s, m, _ := fixture(t)
	m.GoTests[0].Run = "^TestComparison$"
	second := m.GoTests[0]
	second.Name, second.Package = "second", "./library"
	m.GoTests = append(m.GoTests, second)
	m.Properties = append(m.Properties, manifest.Property{Name: "second", Kind: "hold", GoTest: "second"})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var commands int
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		commands++
		if ctx.Err() != nil {
			t.Errorf("started a command after the interrupt: %v", c.Args)
		}
		cancel()
		return checker.Output{Code: -1, Problem: "interrupted"}
	}
	s.model(ctx, selected(m, "go-tests"), nil)
	rows := s.results.Rows
	if commands != 1 || len(rows) != 1 || rows[0].Stage != "selection" || rows[0].Verdict.Detail != "interrupted" {
		t.Fatalf("after %d commands, rows %+v, want only the interrupted selection row", commands, rows)
	}
}

func TestMissingDecidingRowCountsAsNoResult(t *testing.T) {
	s, m, _ := fixture(t)
	m.GoTests = nil
	s.model(t.Context(), selection.Model{Model: m, Stages: []string{"go-tests"}}, nil)
	rows := s.results.Rows
	if len(rows) != 2 || rows[0].Property != "" || rows[0].Stage != "selection" || rows[0].Verdict.Detail != "no selected check ran at this depth" || rows[1].Property != "agrees" || rows[1].Stage != "go-tests" || rows[1].Verdict.Status != verdict.NoResult {
		t.Fatalf("%+v", rows)
	}
}

func TestFaultRowDoesNotHideMissingDecidingRow(t *testing.T) {
	s, m, _ := fixture(t)
	s.results.Rows = []report.Row{{Model: m.ID, Property: "agrees", Stage: "go-tests", Fault: "break-agreement"}}
	s.recordMissing(selection.Model{Model: m, Stages: []string{"go-tests"}}, 0, "", "")
	rows := s.results.Rows
	if len(rows) != 2 || rows[1].Property != "agrees" || rows[1].Stage != "go-tests" || rows[1].Fault != "" ||
		rows[1].Verdict.Status != verdict.NoResult || rows[1].Verdict.Detail != "selected check did not produce a result" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestGoInputsRequireTheSelectedDepth(t *testing.T) {
	s, m, _ := fixture(t)
	delete(m.Depths, "ci")
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		t.Fatalf("ran %v without the selected depth", c.Args)
		return checker.Output{}
	}
	s.model(t.Context(), selection.Model{Model: m, Stages: []string{"go-tests"}}, nil)
	rows := s.results.Rows
	if len(rows) != 1 || rows[0].Model != m.ID || rows[0].Property != "" || rows[0].Stage != "selection" ||
		rows[0].Verdict.Status != verdict.NoResult || rows[0].Verdict.Detail != "model has no depth ci" || s.results.ExitCode() != 1 {
		t.Fatalf("rows=%+v, status=%d", rows, s.results.ExitCode())
	}
}

func TestStageSetupFailureSkipsFaultRows(t *testing.T) {
	for _, stage := range []string{"tools", "setup"} {
		t.Run(stage, func(t *testing.T) {
			s, m, stdout := fixture(t)
			m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}}
			m.Faults = []manifest.Fault{{Name: "break-mutex", Violates: "mutex"}}
			m.Depths["ci"] = manifest.Depth{Exhaustive: &manifest.Search{}}
			s.Tools = func(bool) (map[string]string, error) {
				return map[string]string{"QUINT": "/example/quint"}, nil
			}
			if stage == "tools" {
				t.Setenv("QUINT_ROW", "")
				s.Tools = nil
			} else {
				s.Root = filepath.Join(s.Root, "missing-checkout")
			}
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				t.Fatalf("checker started after %s failure: %v", stage, c.Args)
				return checker.Output{}
			}
			models := []selection.Model{{Model: m, Stages: []string{"typecheck", "exhaustive"}}}
			options := Options{
				Depth: "ci", Report: filepath.Join(s.work, "report.jsonl"), Summary: filepath.Join(s.work, "summary.md"),
			}
			code, err := s.Run(t.Context(), models, options)
			if code != 1 || err != nil || !strings.Contains(stdout.String(), "NORESULT fixture "+stage+":") || strings.Contains(stdout.String(), "break-mutex") {
				t.Fatalf("exit=%d, error=%v, stdout:\n%s", code, err, stdout)
			}
			if stage == "tools" && !strings.Contains(stdout.String(), "QUINT_ROW is unset") {
				t.Fatal(stdout.String())
			}
			for _, path := range []string{options.Report, options.Summary} {
				data, err := os.ReadFile(path)
				if err != nil || !bytes.Contains(data, []byte("fixture")) || bytes.Contains(data, []byte("break-mutex")) {
					t.Errorf("%s: %v\n%s", path, err, data)
				}
			}
		})
	}
}

func TestTemporalPropertiesWithoutExhaustive(t *testing.T) {
	for _, tc := range []struct {
		name, depth    string
		stages         []string
		status, detail string
		exit           int
	}{
		{"simulate-stage", "ci", []string{"simulate"}, verdict.NotRun, "temporal properties require exhaustive", 3},
		{"sim-depth", "sim", nil, verdict.NotRun, "temporal properties require exhaustive", 3},
		{"exhaustive-selected", "ci", []string{"simulate", "exhaustive"}, verdict.Pass, "no violation of live found", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			stdout := s.Stdout.(*bytes.Buffer)
			m.Properties = []manifest.Property{
				{Name: "live", Kind: "hold", Temporal: true},
				{Name: "filtered", Kind: "hold", Temporal: true},
			}
			options := selection.Options{
				Models: []string{m.ID}, Properties: []string{"live"}, Depth: tc.depth, Stages: tc.stages, Jobs: 1,
			}
			if tc.depth == "sim" {
				s.options.Seed, s.options.Samples = "1", 10
				options.Seed, options.Samples = &s.options.Seed, &s.options.Samples
			}
			models, err := selection.Select(t.Context(), s.Root, []manifest.Model{*m}, options, nil, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			wantVerify := slices.Contains(tc.stages, "exhaustive")
			verified := false
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				if wantVerify && isTranspile(c) {
					return checker.Output{Text: transpiled}
				}
				if !wantVerify || verified || !isTLC(c) || tlcCheckOf(t, c) != "q_temporalProps == live" {
					t.Fatalf("unexpected search: %v", c.Args)
				}
				verified = true
				return checker.Output{Text: tlcOK}
			}
			s.options.Depth = tc.depth
			s.model(t.Context(), models[0], nil)
			rows := s.results.Rows
			if verified != wantVerify || s.results.ExitCode() != tc.exit || len(rows) != 1 ||
				rows[0].Model != m.ID || rows[0].Property != "live" || rows[0].Stage != "exhaustive" || rows[0].Fault != "" ||
				rows[0].Verdict.Status != tc.status || rows[0].Verdict.Detail != tc.detail ||
				(!wantVerify && rows[0].Backend != report.Pipeline) || stdout.String() != rows[0].Line()+"\n" {
				t.Fatalf("verified=%t, exit=%d, rows=%+v, stdout:\n%s", verified, s.results.ExitCode(), rows, stdout)
			}
		})
	}
}

func TestDeclaredGoTestBinariesReportTheirCasesAsOneTest(t *testing.T) {
	const both = `<testsuite name="s2" failures="0"><testcase name="TestSecond"></testcase></testsuite>`
	for _, tc := range []struct {
		name, second, status string
		unwritable           bool
		want                 []string
	}{
		{"both passed", both, "pass", false, []string{"TestFirst", "TestSecond"}},
		{"one failed", `<testsuite name="s2" failures="1"><testcase name="TestSecond"><failure>no</failure></testcase></testsuite>`, "fail", false, []string{"TestFirst", "TestSecond"}},
		{"one left no report", "", "pass", false, nil},
		{"the run could not write its events", both, "pass", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := fixture(t)
			m.GoTests = []manifest.GoTest{
				{Name: "first", Module: "mod", Package: "./checks", Run: "^TestFirst$"},
				{Name: "second", Module: "mod", Package: "./checks", Run: "^TestSecond$"},
			}
			m.Properties = []manifest.Property{{Name: "firstAgrees", Kind: "hold", GoTest: "first"}, {Name: "secondAgrees", Kind: "hold", GoTest: "second"}}
			output := filepath.Join(t.TempDir(), "test.xml")
			t.Setenv("XML_OUTPUT_FILE", output)
			outputs := t.TempDir()
			t.Setenv("TEST_UNDECLARED_OUTPUTS_DIR", outputs)
			var written sync.Map
			t.Setenv("TEST_SRCDIR", s.work)
			t.Setenv("LEGION_MODELS_GO_EXEC", "_main/wrapper.sh")
			t.Setenv("LEGION_GO_CASE_ADAPTER", "_main/caprunner")
			t.Setenv("MODELS_GO_TEST_BINARY", `{"model":"fixture","module":"mod","package":"checks","import_path":"example.com/checks","binary":"_main/checks.test","test2json":"_main/test2json"}`)
			s.Tools = func(bool) (map[string]string, error) { return map[string]string{"QUINT": "/example/quint"}, nil }
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				name := strings.Trim(strings.TrimPrefix(c.Args[len(c.Args)-1], "-test.run="), "^$")
				if c.Args[4] != filepath.Join(s.work, "_main/wrapper.sh") || c.Env["LEGION_GO_CASE_ADAPTER"] != "" || c.Env["XML_OUTPUT_FILE"] == output {
					t.Errorf("%s ran %q with adapter %q, reporting to %q", name, c.Args, c.Env["LEGION_GO_CASE_ADAPTER"], c.Env["XML_OUTPUT_FILE"])
				}
				dir := c.Env["TEST_UNDECLARED_OUTPUTS_DIR"]
				if other, taken := written.LoadOrStore(dir, name); taken || filepath.Dir(dir) != outputs {
					t.Errorf("%s writes its outputs in %q, want a directory of its own in %q (another run there: %v)", name, dir, outputs, other)
				}
				suite, status, code := `<testsuite name="s1" failures="0"><testcase name="TestFirst"></testcase></testsuite>`, "pass", 0
				if name == "TestSecond" {
					suite, status = tc.second, tc.status
				}
				if status == "fail" {
					code = 1
				}
				if suite != "" {
					if err := os.WriteFile(c.Env["XML_OUTPUT_FILE"], []byte("<testsuites>"+suite+"</testsuites>"), 0o600); err != nil {
						t.Error(err)
					}
				}
				return checker.Output{Text: goEvents(name, status), Code: code}
			}
			options := Options{Depth: "ci"}
			if tc.unwritable {
				options.Report = t.TempDir()
			}
			status, err := s.Run(t.Context(), []selection.Model{selected(m, "go-tests")}, options)
			if (err != nil) != tc.unwritable || (status == 0) != (tc.status == "pass" && !tc.unwritable) {
				t.Fatalf("status %d, error %v, want a %s", status, err, tc.status)
			}
			data, err := os.ReadFile(output)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			var names []string
			for _, part := range strings.Split(string(data), `<testcase name="`)[1:] {
				name, _, _ := strings.Cut(part, `"`)
				names = append(names, name)
			}
			if !slices.Equal(names, tc.want) {
				t.Fatalf("the run's report holds %q, want %q:\n%s", names, tc.want, data)
			}
		})
	}
}

func TestSelectedGoFaultUsesReportForm(t *testing.T) {
	s, m, stdout := fixture(t)
	m.GoTests[0].Run = "^TestComparison$"
	f := faultPatch(t, s, "break-agreement", "source/logic.go", "baseline", "planted")
	f.Violates = "agrees"
	m.Faults = []manifest.Fault{
		f,
		{Name: "break-mutex", Violates: "mutex"},
		{Name: "break-filtered-property", Violates: "filtered"},
	}
	m.Properties = append(m.Properties, manifest.Property{Name: "mutex", Kind: "hold"})
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if c.Args[1] == "list" {
			return checker.Output{Text: goPackage + "\n"}
		}
		return checker.Output{Text: goEvents("TestComparison", "pass")}
	}
	model := selection.Model{Model: m, Stages: []string{"go-tests"}}
	s.results.Models = []selection.Model{model}
	s.model(t.Context(), model, nil)
	rows := s.results.Rows
	if len(rows) != 3 || rows[0].Verdict.Status != verdict.Pass || rows[1].Fault != "break-agreement" ||
		rows[1].Verdict.Status != verdict.Fail || rows[2].Fault != "break-mutex" ||
		rows[2].Verdict.Status != verdict.NotRun || rows[2].Verdict.Detail != "fault requires exhaustive" || s.results.ExitCode() != 1 {
		t.Fatalf("rows=%+v, status=%d", rows, s.results.ExitCode())
	}
	const line = "FAIL fixture agrees fault break-agreement go-tests: fault escaped:"
	if !strings.Contains(stdout.String(), line) || !strings.Contains(s.results.Summary(), "- `fixture` / `agrees` / fault `break-agreement` (go-tests): **FAIL** — fault escaped:") {
		t.Fatalf("stdout:\n%s\nsummary:\n%s", stdout, s.results.Summary())
	}
}

func TestInterruptedRunFailsEachUnstartedModel(t *testing.T) {
	r, first, stdout := leanFixture(t)
	first.Stages = []string{"build"}
	second, third := first, first
	second.ID, third.ID = "second", "third"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	r.Capture = func(_ context.Context, c checker.Command) checker.Output {
		calls++
		out := lakeOutput(t, c)
		cancel()
		return out
	}
	path := filepath.Join(r.Root, "report.jsonl")
	status, err := r.Run(ctx, []selection.Model{first, second, third}, Options{Depth: "ci", Report: path})
	if status != 1 || err != nil || calls != 1 {
		t.Fatalf("status=%d, calls=%d, err=%v", status, calls, err)
	}
	events := reportEvents(t, path)
	for _, id := range []string{"second", "third"} {
		if !strings.Contains(stdout.String(), "NORESULT "+id+" selection: interrupted") {
			t.Fatalf("no interruption row for %s:\n%s", id, stdout)
		}
		var terminal []string
		for _, e := range events {
			if e.Package == "models:"+id && (e.Action == "pass" || e.Action == "fail") {
				terminal = append(terminal, e.Test+":"+e.Action)
			}
		}
		if !slices.Equal(terminal, []string{":fail"}) {
			t.Errorf("%s terminal report events = %v, want [:fail]", id, terminal)
		}
	}
}

func scriptedFaults(t *testing.T, count int) (Runner, selection.Model, *bytes.Buffer) {
	t.Helper()
	t.Setenv("MODELS_JAVA", "0")
	s, m := quintFixture(t)
	m.Stages = []string{"test"}
	file(t, s.Root, "model/model.qnt", "module main {\n  val guard = true\n  run refusedTest = guard\n}\n")
	file(t, s.Root, "patches/planted.patch", "--- a/model/model.qnt\n+++ b/model/model.qnt\n@@ -1,3 +1,3 @@\n module main {\n-  val guard = true\n+  val guard = false\n   run refusedTest = guard\n")
	for i := range count {
		m.Faults = append(m.Faults, manifest.Fault{Name: fmt.Sprintf("planted-%d", i), Patch: "patches/planted.patch", Violates: "mutex", Tests: []string{"refusedTest"}})
	}
	s.Tools = func(bool) (map[string]string, error) {
		return map[string]string{"QUINT": "/quint", "QUINT_VERSION": "0.35.0", "QUINT_EVALUATOR_VERSION": "0.8.0"}, nil
	}
	return s.Runner, m, s.Stdout.(*bytes.Buffer)
}

var refused = checker.Output{Text: "\n  main\n    1) refusedTest failed after 1 test(s)\n\n  1 failed\n", Code: 1}

func TestAFaultCountsOnlyWhenItsTestsPassUnpatched(t *testing.T) {
	const undecided = "NORESULT fixture mutex fault planted-0 test: unpatched tests did not pass: model/model.qnt"
	for _, tc := range []struct {
		name      string
		unpatched func(context.Context, context.CancelFunc) checker.Output
		status    int
		want      []string
	}{
		{"they pass", func(context.Context, context.CancelFunc) checker.Output {
			return checker.Output{Text: "  1 passing (2ms)\n"}
		}, 0, []string{"PASS fixture test: ", "PASS fixture mutex fault planted-0 test: caught: refusedTest failed"}},
		{"they fail", func(context.Context, context.CancelFunc) checker.Output {
			return refused
		}, 1, []string{"FAIL fixture test: ", undecided}},
		{"they reach the limit", func(ctx context.Context, _ context.CancelFunc) checker.Output {
			<-ctx.Done()
			return checker.Output{Code: -1, Problem: ctx.Err().Error()}
		}, 1, []string{"NORESULT fixture test: reached the ci limit of 1m", undecided}},
		{"they are interrupted", func(_ context.Context, interrupt context.CancelFunc) checker.Output {
			interrupt()
			return checker.Output{Code: -1, Problem: checker.Interrupted}
		}, 1, []string{"NORESULT fixture selection: interrupted"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, m, stdout := scriptedFaults(t, 1)
			depth := m.Depths["ci"]
			depth.Limit = "1m"
			m.Depths["ci"] = depth
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				caught := make(chan struct{})
				r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
					switch {
					case c.Args[0] == "git":
						return checker.Capture(ctx, c)
					case slices.Contains(c.Args, "--match"):
						defer close(caught)
						return refused
					}
					select {
					case <-caught:
						synctest.Wait()
					case <-time.After(10 * time.Second):
						t.Error("the fault's copy did not run beside the unpatched tests")
					}
					return tc.unpatched(ctx, cancel)
				}
				status, err := r.Run(ctx, []selection.Model{m}, Options{Depth: "ci", Jobs: 4, EnforceLimit: true})
				if status != tc.status || err != nil {
					t.Errorf("status = %d, want %d, err = %v", status, tc.status, err)
				}
			})
			var rows []string
			for line := range strings.Lines(stdout.String()) {
				if strings.HasPrefix(line, "PASS ") || strings.HasPrefix(line, "FAIL ") || strings.HasPrefix(line, "NORESULT ") {
					rows = append(rows, line)
				}
			}
			if !slices.EqualFunc(rows, tc.want, strings.HasPrefix) {
				t.Errorf("rows = %q, want %q", rows, tc.want)
			}
		})
	}
}

func TestFaultCopiesAndUnpatchedTestsShareTheJobs(t *testing.T) {
	r, m, stdout := scriptedFaults(t, 4)
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		running, most := 0, 0
		count := func(n int) {
			mu.Lock()
			defer mu.Unlock()
			running += n
			most = max(most, running)
		}
		r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			if c.Args[0] == "git" {
				return checker.Capture(ctx, c)
			}
			count(1)
			defer count(-1)
			time.Sleep(time.Second)
			if slices.Contains(c.Args, "--match") {
				return refused
			}
			return checker.Output{Text: "  1 passing (2ms)\n"}
		}
		run(t, r, []selection.Model{m}, Options{Depth: "ci", Jobs: 2}, 0)
		if most != 2 {
			t.Errorf("%d processes ran at once with 2 jobs", most)
		}
	})
	if got := strings.Count(stdout.String(), "caught: refusedTest failed"); got != 4 {
		t.Errorf("%d of 4 faults caught:\n%s", got, stdout)
	}
}

func TestFaultCopiesFollowTheUnpatchedTests(t *testing.T) {
	for _, o := range []Options{{Depth: "ci", Jobs: 1}, {Depth: "deep", Jobs: 4}} {
		t.Run(fmt.Sprintf("%s at %d jobs", o.Depth, o.Jobs), func(t *testing.T) {
			r, m, stdout := scriptedFaults(t, 1)
			file(t, r.Root, "model/more.qnt", "module more {\n  run moreTest = true\n}\n")
			m.Quint.Tests = append(m.Quint.Tests, "more.qnt")
			var unpatched atomic.Int32
			synctest.Test(t, func(t *testing.T) {
				r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
					git, copied := c.Args[0] == "git", slices.Contains(c.Args, "--match")
					if n := unpatched.Load(); (git || copied) && n != 2 {
						t.Errorf("the fault's copy ran %v after %d of 2 unpatched files", c.Args, n)
					}
					switch {
					case git:
						return checker.Capture(ctx, c)
					case copied:
						return refused
					}
					time.Sleep(time.Second)
					unpatched.Add(1)
					return checker.Output{Text: "  1 passing (2ms)\n"}
				}
				run(t, r, []selection.Model{m}, o, 0)
			})
			if !strings.Contains(stdout.String(), "caught: refusedTest failed") {
				t.Errorf("the fault was not caught:\n%s", stdout)
			}
		})
	}
}
