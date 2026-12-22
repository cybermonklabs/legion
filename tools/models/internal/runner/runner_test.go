package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	for _, name := range []string{"model/model.qnt", "model/README.md", "source/logic.go", "fixed/data.json", "mod/go.sum", "mod/checks/main_test.go", "mod/checks/testdata/case", "mod/library/dep.go", "mod/library/embed/file.txt", "mod/unrelated/unused.go", "MODULE.bazel", ".bazelversion"} {
		file(t, root, name, "")
	}
	file(t, root, "mod/go.mod", "go 1.27.3\n")
	s.Packages = func(context.Context, manifest.GoTest) (map[string][]string, error) {
		return map[string][]string{"mod/checks": nil, "mod/library": {"embed/file.txt"}}, nil
	}
	return s, m, &stdout
}

func TestCheckTreeKeepsOnlyItsInputs(t *testing.T) {
	s, m, _ := fixture(t)
	for _, tc := range []struct {
		name    string
		options treeOptions
	}{{"model", treeOptions{}}, {"lean", treeOptions{lean: true}}, {"go", treeOptions{test: &m.GoTests[0]}}} {
		t.Run(tc.name, func(t *testing.T) {
			tree, err := s.tree(t.Context(), m, tc.options)
			if err != nil {
				t.Fatal(err)
			}
			if !manifest.RegularFile(filepath.Join(tree, "model/model.qnt")) || manifest.RegularFile(filepath.Join(tree, "source/logic.go")) != (tc.name != "model") {
				t.Fatalf("model or code copies: %s", tree)
			}
			for _, name := range []string{"fixed/data.json", "mod/go.mod", "mod/go.sum", "mod/checks/main_test.go", "mod/checks/testdata/case", "mod/library/dep.go", "mod/library/embed/file.txt", "MODULE.bazel", ".bazelversion"} {
				if got := manifest.RegularFile(filepath.Join(tree, name)); got != (tc.name == "go") {
					t.Errorf("%s copied: %t", name, got)
				}
			}
			if _, err := os.Stat(filepath.Join(tree, "mod/unrelated")); !os.IsNotExist(err) {
				t.Fatalf("unrelated: %v", err)
			}
		})
	}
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

// An interrupt during one Go test records no row for it and starts no later Go
// test, although the tests run in parallel groups: the model's one row is its
// interrupted selection row.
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
	// No Go stage produced a row for this property.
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
			s.Tools = func(context.Context, string, bool, io.Writer) (map[string]string, error) {
				return map[string]string{"QUINT": "/example/quint"}, nil
			}
			if stage == "tools" {
				dir := t.TempDir()
				if err := os.Chmod(dir, 0o770); err != nil {
					t.Fatal(err)
				}
				t.Setenv("MODELS_TOOLS_DIR", dir)
				s.Tools = nil // Use the real permission check.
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
	// The Quint fault's property is checked by no selected stage, so it reports NOTRUN.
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
