package runner

import (
	"bytes"
	"context"
	"encoding/json"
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

	"github.com/cybermonklabs/legion/tools/internal/testcheckout"
	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/report"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

// TestMain runs the tests in the checkout's directory of this package, as go test does, with a
// build cache every go they start can write. Under Bazel the test starts in its runfiles tree of
// links, and the repository TestActualNestedModelCommand reads is the checkout, whose own manifest
// and paths manifest.Load validates (a runfiles tree of links is not one); this file's link
// resolves to the checkout's copy. The ci configuration passes the job's GOCACHE to each test
// (.bazelrc), the sandbox mounts it read-only, and a go that cannot write its cache fails: under
// Bazel such a test's go builds into a cache of its own under TEST_TMPDIR, empty at the start.
func TestMain(m *testing.M) {
	if tmp := os.Getenv("TEST_TMPDIR"); tmp != "" && !writableDir(os.Getenv("GOCACHE")) {
		if err := os.Setenv("GOCACHE", filepath.Join(tmp, "gocache")); err != nil {
			fmt.Fprintln(os.Stderr, "TestMain:", err)
			os.Exit(1)
		}
	}
	testcheckout.Main(m, "runner_test.go")
}

// writableDir answers whether dir names a directory a file can be made in.
func writableDir(dir string) bool {
	if dir == "" {
		return false
	}
	probe, err := os.CreateTemp(dir, ".writable-")
	if err != nil {
		return false
	}
	probe.Close()
	return os.Remove(probe.Name()) == nil
}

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
	for _, name := range []string{"model/model.qnt", "model/README.md", "source/logic.go", "fixed/data.json", "mod/go.sum", "mod/checks/main_test.go", "mod/checks/testdata/case", "mod/library/dep.go", "mod/library/embed/file.txt", "mod/unrelated/unused.go", manifest.ToolRows} {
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
			for _, name := range []string{"fixed/data.json", "mod/go.mod", "mod/go.sum", "mod/checks/main_test.go", "mod/checks/testdata/case", "mod/library/dep.go", "mod/library/embed/file.txt", manifest.ToolRows} {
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

func TestInterruptDuringGoScratchTreeSetup(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cancelOnList int
	}{
		{"baseline tree", 1},
		{"fault tree", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, stdout := fixture(t)
			m.GoTests[0].Run = "^TestComparison$"
			f := faultPatch(t, s, "break-agreement", "source/logic.go", "baseline", "faulty")
			f.Violates = "agrees"
			m.Faults = []manifest.Fault{f}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			list := s.Packages
			var listings int
			s.Packages = func(ctx context.Context, test manifest.GoTest) (map[string][]string, error) {
				listings++
				if listings == tc.cancelOnList {
					cancel()
				}
				return list(ctx, test)
			}
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				if ctx.Err() != nil {
					t.Errorf("started a command after cancellation: %v", c.Args)
					return checker.Output{Code: 1}
				}
				switch c.Args[1] {
				case "list":
					return checker.Output{Text: goPackage + "\n"}
				case "test":
					return checker.Output{Text: goEvents("TestComparison", "pass")}
				default:
					t.Errorf("unexpected command %v", c.Args)
					return checker.Output{Code: 1}
				}
			}
			s.model(ctx, selected(m, "go-tests"), nil)
			rows := s.results.Rows
			if listings != tc.cancelOnList || len(rows) == 0 || strings.Contains(stdout.String(), "context canceled") {
				t.Fatalf("package listings: %d, output:\n%s", listings, stdout)
			}
			last := rows[len(rows)-1]
			if last.Stage != "selection" || last.Verdict.Status != verdict.NoResult || last.Verdict.Detail != "interrupted" {
				t.Fatalf("missing final interrupted selection row: %v", rows)
			}
			if tc.cancelOnList == 1 {
				if len(rows) != 1 {
					t.Fatalf("expected only the selection row: %v", rows)
				}
				return
			}
			if len(rows) != 2 || rows[0].Stage != "go-tests" || rows[0].Fault != "" || rows[0].Verdict.Status != verdict.Pass {
				t.Fatalf("expected baseline PASS and only one interruption row: %v", rows)
			}
		})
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

// A Go test that finished keeps its row although the interrupt cut short a
// test before it in manifest order: the run leaves out only the unfinished
// checks, and reports the interrupt after them.
func TestInterruptKeepsRowsOfFinishedGoTests(t *testing.T) {
	s, m, _ := fixture(t)
	s.options.Jobs = 2
	m.GoTests[0].Name, m.GoTests[0].Run = "first", "^TestFirst$"
	second := m.GoTests[0]
	second.Name, second.Run, second.Package = "second", "^TestSecond$", "./library"
	m.GoTests = append(m.GoTests, second)
	m.Properties = []manifest.Property{{Name: "firstAgrees", Kind: "hold", GoTest: "first"}, {Name: "secondAgrees", Kind: "hold", GoTest: "second"}}
	// The bubble makes the order exact: the first test is interrupted only
	// after the second test's worker has returned its row.
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		finished := make(chan struct{})
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			if c.Args[1] == "list" {
				return checker.Output{Text: goPackage + "\n"}
			}
			if name := strings.Trim(c.Args[slices.Index(c.Args, "-run")+1], "^$"); name == "TestSecond" {
				defer close(finished)
				return checker.Output{Text: goEvents(name, "pass")}
			}
			<-finished
			synctest.Wait()
			cancel()
			return checker.Output{Code: -1, Problem: "interrupted"}
		}
		s.model(ctx, selected(m, "go-tests"), nil)
	})
	rows := s.results.Rows
	if len(rows) != 2 || rows[0].Property != "secondAgrees" || rows[0].Stage != "go-tests" || rows[0].Verdict.Status != verdict.Pass ||
		rows[1].Stage != "selection" || rows[1].Verdict.Detail != "interrupted" {
		t.Fatalf("rows %+v, want the finished second test's row and then the interrupted selection row", rows)
	}
}

// A go test that exited on its own keeps its outcome when the interrupt lands
// after its exit and before the runner reads the outcome: the run decides from
// the process, which the interrupt did not stop, not from the context.
func TestInterruptAfterAGoTestExitsKeepsItsRow(t *testing.T) {
	for _, tc := range []struct {
		name   string
		out    checker.Output
		status string
	}{
		{"passed", checker.Output{Text: goEvents("TestComparison", "pass")}, verdict.Pass},
		{"build failed", checker.Output{Code: 1, Stderr: "undefined: x\n"}, verdict.NoResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := fixture(t)
			m.GoTests[0].Run = "^TestComparison$"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				if c.Args[1] == "list" {
					return checker.Output{Text: goPackage + "\n"}
				}
				cancel()
				return tc.out
			}
			s.model(ctx, selected(m, "go-tests"), nil)
			rows := s.results.Rows
			if len(rows) != 2 || rows[0].Property != "agrees" || rows[0].Stage != "go-tests" || rows[0].Verdict.Status != tc.status ||
				rows[1].Stage != "selection" || rows[1].Verdict.Detail != "interrupted" {
				t.Fatalf("rows %+v, want the exited test's %s row and then the interrupted selection row", rows, tc.status)
			}
		})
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

func TestWitnessAndTemporalFaultsRequireExhaustive(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{
		{Name: "reach", Kind: "witness"},
		{Name: "liveness", Kind: "hold", Temporal: true},
	}
	m.Faults = []manifest.Fault{
		{Name: "break-liveness", Violates: "liveness"},
		{Name: "break-reach", Violates: "reach"},
	}
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if c.Args[1] == "run" && slices.Contains(c.Args, "--witnesses") && slices.Contains(c.Args, "reach") {
			return checker.Output{Text: "[observed] Observed reach (1ms).\n"}
		}
		t.Errorf("unexpected check with only simulate selected: %v", c.Args)
		return checker.Output{Code: 1}
	}
	s.model(t.Context(), selection.Model{Model: *m, Stages: []string{"simulate"}}, nil)
	var got []report.Row
	for _, row := range s.results.Rows {
		if row.Fault != "" {
			got = append(got, row)
		}
	}
	var want []report.Row
	for _, fault := range m.Faults {
		want = append(want, report.Row{Model: m.ID, Property: fault.Violates, Stage: "exhaustive", Fault: fault.Name,
			Verdict: verdict.Verdict{Status: verdict.NotRun, Detail: "fault requires exhaustive"}, Backend: report.Pipeline})
	}
	if !slices.Equal(got, want) {
		t.Fatalf("faults = %+v, want %+v", got, want)
	}
}

func TestGoTagsReachListingAndTest(t *testing.T) {
	s, m, stdout := fixture(t)
	s.options.Report = filepath.Join(s.Root, "report.jsonl")
	text := goEvents("TestComparison", "pass")
	calls := 0
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		calls++
		base := []string{"go"}
		var args []string
		var out checker.Output
		base = append(base, "list", "-tags", "linux_model,lean")
		if calls == 1 {
			if !slices.Equal(c.Args[:5], append(base, "-deps")) || c.Timeout != 5*time.Minute || !c.SplitStderr {
				t.Fatalf("deps: %v", c.Args)
			}
			return checker.Output{Text: filepath.Join(s.Root, "mod/checks") + "\n" + filepath.Join(s.Root, "mod/library") + "\n"}
		}
		if c.Env["LEGION_MODEL_INPUTS"] != filepath.Join(filepath.Dir(c.Dir), "fixed/data.json") {
			t.Fatalf("inputs: %q", c.Env["LEGION_MODEL_INPUTS"])
		}
		switch calls {
		case 2:
			args = append(base, "-f", "{{.ImportPath}}", "./checks")
			out = checker.Output{Text: goPackage + "\n", Elapsed: new(500 * time.Millisecond)}
		case 3:
			base[1] = "test"
			args = append(base, "-trimpath", "-count=1", "-list", "TestComp", "./checks")
			out = checker.Output{Text: "TestComparison\n", Elapsed: new(time.Second)}
		case 4:
			base[1] = "test"
			args = append(base, "-trimpath", "-count=1", "-json", "-run", "TestComp", "./checks")
			out = checker.Output{Text: text, Elapsed: new(2 * time.Second)}
		default:
			t.Fatalf("unplanned command: %v", c.Args)
		}
		if !slices.Equal(c.Args, args) {
			t.Fatalf("%v, want %v", c.Args, args)
		}
		return out
	}
	packages := &selection.Packages{Root: s.Root, Run: s.Capture}
	s.Packages = packages.List
	model := selection.Model{Model: m, Stages: []string{"go-tests"}}
	if got := selection.Changed(t.Context(), s.Root, []selection.Model{model}, []string{"mod/library/dep.go"}, packages.List, io.Discard); len(got) != 1 {
		t.Fatal(got)
	}
	s.model(t.Context(), model, nil)
	rows := s.results.Rows
	if calls != 4 || len(rows) != 1 || rows[0].Verdict.Status != verdict.Pass || rows[0].Elapsed == nil || *rows[0].Elapsed != 3500*time.Millisecond || !strings.Contains(stdout.String(), "time=3.5s]") || strings.Join(s.results.GoEvents, "\n")+"\n" != text {
		t.Fatalf("calls=%d: %+v\n%s", calls, rows, stdout)
	}
}

func TestGoTestsGetOnlyTheSeedsAndCasesFromTheDepth(t *testing.T) {
	s, m, _ := fixture(t)
	m.Depths["ci"] = manifest.Depth{Seeds: []string{"20903", "20"}, Cases: "37"}
	m.GoTests[0].Run = "^TestComparison$"
	s.env["LEGION_MODEL_SEEDS"], s.env["LEGION_MODEL_CASES"] = "not-from-depth", "not-from-depth"
	for _, tc := range []struct{ depth, seeds, cases string }{{"ci", "20903,20", "37"}, {"deep", "", ""}} {
		t.Run(tc.depth, func(t *testing.T) {
			s.options.Depth = tc.depth
			s.results = report.Run{}
			calls := 0
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				calls++
				seeds, seedSet := c.Env["LEGION_MODEL_SEEDS"]
				cases, caseSet := c.Env["LEGION_MODEL_CASES"]
				if seeds != tc.seeds || cases != tc.cases || seedSet != (tc.seeds != "") || caseSet != (tc.cases != "") {
					t.Fatalf("seeds=%q cases=%q", seeds, cases)
				}
				if c.Args[1] == "list" {
					return checker.Output{Text: goPackage + "\n"}
				}
				return checker.Output{Text: goEvents("TestComparison", "pass")}
			}
			s.model(t.Context(), selection.Model{Model: m, Stages: []string{"go-tests"}}, nil)
			if calls != 2 || len(s.results.Rows) != 1 || s.results.Rows[0].Verdict.Status != verdict.Pass {
				t.Fatalf("calls=%d, rows=%+v", calls, s.results.Rows)
			}
			if len(s.results.GoEvents) != 0 {
				t.Fatal("kept Go events without a report")
			}
		})
	}
}

// The simulate, exhaustive and go-tests stages run side by side. An interrupt during simulation
// stops the TLC run and the Go test running beside it, records neither, starts nothing after it,
// and leaves the model's one interrupted row after the check that had finished.
func TestInterruptDuringSimulateStopsEveryStageAndStartsNothingAfterIt(t *testing.T) {
	s, m := searchFixture(t)
	t.Setenv("MODELS_JAVA", "1")
	s.env["APALACHE_VERSION"] = "0.62.4"
	m.Depths["deep"] = m.Depths["ci"]
	m.Properties = append(m.Properties,
		manifest.Property{Name: "expected", Kind: "violate"},
		manifest.Property{Name: "agrees", Kind: "hold", GoTest: "comparison"},
	)
	m.Inputs = append(m.Inputs, manifest.Input{
		Family: "approved", Path: "shard_{shard}.qnt", Shards: 2, Depth: "deep", Use: "tlc-main", Timeout: "1m",
	})
	s.Tools = func(context.Context, string, bool, io.Writer) (map[string]string, error) { return s.env, nil }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	var interrupted atomic.Bool
	tlcStarted, goStarted, holds := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var tlcOnce, goOnce sync.Once
	blocked := func(ctx context.Context, started chan struct{}, once *sync.Once) checker.Output {
		once.Do(func() { close(started) })
		<-ctx.Done()
		return checker.Output{Code: -1, Problem: "interrupted"}
	}
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		calls.Add(1)
		if interrupted.Load() {
			t.Errorf("checker started after the interrupt: %v", c.Args)
		}
		switch {
		case isTranspile(c):
			return checker.Output{Text: transpiled}
		case isTLC(c):
			return blocked(ctx, tlcStarted, &tlcOnce)
		case c.Args[0] == "go" && c.Args[1] == "list":
			return checker.Output{Text: goPackage + "\n"}
		case c.Args[0] == "go" && slices.Contains(c.Args, "-list"):
			return checker.Output{Text: "TestComp\n"}
		case c.Args[0] == "go":
			return blocked(ctx, goStarted, &goOnce)
		case c.Args[1] == "run" && slices.Contains(c.Args, "--invariants"):
			defer close(holds)
			return checker.Output{Text: simOK}
		case c.Args[1] == "run" && slices.Contains(c.Args, "--invariant=expected"):
			// The interrupt lands once the hold batch has finished and the other stages have started.
			for _, started := range []chan struct{}{holds, tlcStarted, goStarted} {
				select {
				case <-started:
				case <-time.After(10 * time.Second):
					t.Error("the exhaustive and go-tests stages did not run beside simulation")
				}
			}
			interrupted.Store(true)
			cancel()
			return checker.Output{Code: -1, Problem: "interrupted"}
		}
		t.Errorf("unexpected checker: %v", c.Args)
		return checker.Output{}
	}
	path := filepath.Join(s.work, "report.jsonl")
	model := selected(*m, "simulate", "exhaustive", "go-tests")
	// The simulation holds a slot while it waits for TLC and go test, so the pool is the test's own,
	// not one slot per CPU of the machine running it.
	status, err := s.Run(ctx, []selection.Model{model}, Options{Depth: "deep", Report: path, Jobs: 4})
	// The simulations, the transpile, TLC's combined hold run, and go list, go test -list and go test.
	if status != 1 || err != nil || calls.Load() != 7 {
		t.Fatalf("status=%d, calls=%d, err=%v", status, calls.Load(), err)
	}
	lines := func(text string) []string {
		var rows []string
		for line := range strings.SplitSeq(text, "\n") {
			if strings.Contains(line, " [backend=") {
				rows = append(rows, strings.SplitN(line, " [backend=", 2)[0])
			}
		}
		return rows
	}
	var output strings.Builder
	for _, e := range reportEvents(t, path) {
		output.WriteString(e.Output)
	}
	want := []string{"PASS fixture mutex simulate: no violation of mutex found", "NORESULT fixture selection: interrupted"}
	for _, text := range []string{s.Stdout.(*bytes.Buffer).String(), output.String()} {
		if got := lines(text); !slices.Equal(got, want) {
			t.Errorf("rows %q, want %q", got, want)
		}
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
