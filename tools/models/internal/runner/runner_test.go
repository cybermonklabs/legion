package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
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

func TestDeclaredGoTestBinaryRunsOnlyForTheTagsItWasBuiltWith(t *testing.T) {
	for _, tc := range []struct {
		name, binaryTags string
		testTags         []string
		declared         bool
	}{
		{"the test's tags in another order", `,"tags":["testhooks","e2e"]`, []string{"e2e", "testhooks"}, true},
		{"no tags for a tagged test", ``, []string{"testhooks"}, false},
		{"fewer tags than the test's", `,"tags":["testhooks"]`, []string{"testhooks", "e2e"}, false},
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
