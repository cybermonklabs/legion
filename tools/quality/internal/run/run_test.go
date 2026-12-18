package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// fakeTool is a Tool whose Plan and Run do what each test sets, and which records each call. Its
// name is one of census.ToolNames, whose classes select it.
type fakeTool struct {
	name     string
	pin      string
	triggers []string
	configs  []string
	plan     func(ctx context.Context, env Env, base, head []string, whole bool) (Plan, error)
	run      func(ctx context.Context, env Env, side Side, plan Plan) (Result, error)

	mu    sync.Mutex
	calls []string
	sides []Side
}

func (f *fakeTool) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeTool) Name() string       { return f.name }
func (f *fakeTool) Triggers() []string { return f.triggers }
func (f *fakeTool) Configs() []string  { return f.configs }

// Plan is the test's plan, with the tool's pin where it names none.
func (f *fakeTool) Plan(ctx context.Context, env Env, base, head []string, whole bool) (Plan, error) {
	f.record("plan")
	plan := Plan{Whole: whole}
	if f.plan != nil {
		var err error
		if plan, err = f.plan(ctx, env, base, head, whole); err != nil {
			return Plan{}, err
		}
	}
	if plan.Pin == "" {
		plan.Pin = f.pin
	}
	return plan, nil
}

func (f *fakeTool) Run(ctx context.Context, env Env, side Side, plan Plan) (Result, error) {
	f.record("run " + side.Name)
	f.mu.Lock()
	f.sides = append(f.sides, side)
	f.mu.Unlock()
	if f.run != nil {
		return f.run(ctx, env, side, plan)
	}
	return Result{Version: f.pin, Inputs: len(side.Files)}, nil
}

func (f *fakeTool) ran(side string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == "run "+side {
			return true
		}
	}
	return false
}

func shellTool() *fakeTool {
	return &fakeTool{name: "shellcheck", pin: "0.11.0"}
}

// classesBy is an Env.Classes that answers each path of a batch with of.
func classesBy(of func(side, path string) string) func(string, []string) (map[string]string, error) {
	return func(side string, paths []string) (map[string]string, error) {
		out := make(map[string]string, len(paths))
		for _, p := range paths {
			out[p] = of(side, p)
		}
		return out, nil
	}
}

// noConfig is the ConfigSource of an Env that holds no configuration file.
func noConfig(name string) (string, bool, error) {
	return "", false, fmt.Errorf("the fake Env holds no configuration file %s", name)
}

// fakeEnv is an Env with no repository: Classes reads classes, the same at both sides.
func fakeEnv(t *testing.T, classes map[string]string) Env {
	t.Helper()
	return Env{
		BaseRoot:     t.TempDir(),
		HeadRoot:     t.TempDir(),
		Temp:         t.TempDir(),
		Classes:      classesBy(func(_, path string) string { return classes[path] }),
		ConfigSource: noConfig,
		Deadline:     time.Minute,
	}
}

func shFinding(path string, line int, anchor string) diag.Finding {
	return diag.Finding{Tool: "shellcheck", Rule: "SC2086", Path: path, Line: line, Message: "Double quote to prevent globbing and word splitting.", Anchor: anchor}
}

func requireStatus(t *testing.T, row Row, status string) {
	t.Helper()
	if row.Status != status {
		t.Fatalf("Status = %q (reason %q), want %q", row.Status, row.Reason, status)
	}
}

func requireReason(t *testing.T, row Row, part string) {
	t.Helper()
	if !strings.Contains(row.Reason, part) {
		t.Fatalf("Reason = %q, want it to hold %q", row.Reason, part)
	}
}

// TestRowIsPartialWhenTheToolLeftChangedFilesUnread: a tool that ran but could not read some
// changed files keeps what it read and names each file it did not; PARTIAL is not clean.
func TestRowIsPartialWhenTheToolLeftChangedFilesUnread(t *testing.T) {
	env := fakeEnv(t, map[string]string{"a.sh": "shell", "b.sh": "shell"})
	tool := shellTool()
	tool.plan = func(context.Context, Env, []string, []string, bool) (Plan, error) {
		return Plan{Unread: []string{"b.sh"}}, nil
	}
	tool.run = func(_ context.Context, _ Env, side Side, _ Plan) (Result, error) {
		res := Result{Version: "0.11.0", Inputs: 1}
		if side.Name == "head" {
			res.Findings = []diag.Finding{shFinding("a.sh", 1, "echo $1")}
			res.Unread = []string{"a2.sh"}
		}
		return res, nil
	}
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}, {Status: 'M', Path: "b.sh"}})
	requireStatus(t, row, StatusPartial)
	if !reflect.DeepEqual(row.Unread, []string{"a2.sh", "b.sh"}) {
		t.Fatalf("Unread = %v, want [a2.sh b.sh]", row.Unread)
	}
	if len(row.Delta.New) != 1 {
		t.Fatalf("Delta = %+v, want the one finding it read kept as New", row.Delta)
	}
}

// TestRowWithUnreadFilesAndNoInputIsStillFailed: zero inputs stay FAILED, whatever is unread.
func TestRowWithUnreadFilesAndNoInputIsStillFailed(t *testing.T) {
	env := fakeEnv(t, map[string]string{"a.sh": "shell"})
	tool := shellTool()
	tool.run = func(context.Context, Env, Side, Plan) (Result, error) {
		return Result{Version: "0.11.0", Unread: []string{"a.sh"}}, nil
	}
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusFailed)
}

// TestZeroInputsReasonNamesTheUnreadFiles: when every changed file of a side is one the tool did
// not read (no tsc program holds any of them), the FAILED reason names those files.
func TestZeroInputsReasonNamesTheUnreadFiles(t *testing.T) {
	env := fakeEnv(t, map[string]string{"scripts/a.ts": "typescript", "scripts/b.ts": "typescript"})
	tool := &fakeTool{name: "tsc", pin: "5.9.3"}
	tool.plan = func(context.Context, Env, []string, []string, bool) (Plan, error) {
		return Plan{Unread: []string{"scripts/a.ts", "scripts/b.ts"}}, nil
	}
	tool.run = func(context.Context, Env, Side, Plan) (Result, error) {
		return Result{Version: "5.9.3"}, nil
	}
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "scripts/a.ts"}, {Status: 'M', Path: "scripts/b.ts"}})
	requireStatus(t, row, StatusFailed)
	requireReason(t, row, "read 0 inputs")
	requireReason(t, row, "scripts/a.ts, scripts/b.ts")
}

// TestSettledFilesReadNoInputAndDoNotFailTheRow: a plan that read a changed file and found nothing
// to analyse in it, such as a go.mod whose change moves nothing golangci-lint reads, settles it,
// so a side of settled files alone reads no input and the row still ran. A changed file the plan
// did not settle fails the row as before.
func TestSettledFilesReadNoInputAndDoNotFailTheRow(t *testing.T) {
	env := fakeEnv(t, map[string]string{"packages/daemon/go.mod": "go-module", "packages/daemon/go.sum": "go-module"})
	tool := &fakeTool{name: "golangci-lint", pin: "2.15.0"}
	tool.run = func(context.Context, Env, Side, Plan) (Result, error) {
		return Result{Version: "2.15.0"}, nil
	}
	changes := []gitx.Change{{Status: 'M', Path: "packages/daemon/go.mod"}, {Status: 'M', Path: "packages/daemon/go.sum"}}
	tool.plan = func(context.Context, Env, []string, []string, bool) (Plan, error) {
		return Plan{Settled: []string{"packages/daemon/go.mod", "packages/daemon/go.sum"}}, nil
	}
	row := Execute(context.Background(), tool, env, changes)
	requireStatus(t, row, StatusRan)
	if row.Inputs != [2]int{0, 0} {
		t.Fatalf("inputs %v, want none read", row.Inputs)
	}
	// The control: with one of them unsettled, the row fails as a tool that read nothing.
	tool.plan = func(context.Context, Env, []string, []string, bool) (Plan, error) {
		return Plan{Settled: []string{"packages/daemon/go.mod"}}, nil
	}
	requireStatus(t, Execute(context.Background(), tool, env, changes), StatusFailed)
}

func TestNotSelectedToolSaysWhy(t *testing.T) {
	tool := &fakeTool{name: "golangci-lint", pin: "2.15.0"}
	env := fakeEnv(t, map[string]string{"README.md": "markdown"})
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "README.md"}})
	requireStatus(t, row, StatusNotApplicable)
	requireReason(t, row, "go, go-module")
	if len(tool.calls) != 0 {
		t.Fatalf("a tool the change does not select was called: %v", tool.calls)
	}

	tsc := &fakeTool{name: "tsc", pin: "5.9.3", triggers: []string{"package.json", "tsconfig*.json"}}
	row = Execute(context.Background(), tsc, env, []gitx.Change{{Status: 'M', Path: "README.md"}})
	requireStatus(t, row, StatusNotApplicable)
	requireReason(t, row, "typescript, javascript")
	requireReason(t, row, "package.json or tsconfig*.json")
}

func TestSelectRenameSelectsBothPaths(t *testing.T) {
	env := fakeEnv(t, map[string]string{"a/old.sh": "shell", "b/new.sh": "shell"})
	base, head, whole, err := Select(shellTool(), env, []gitx.Change{{Status: 'R', Path: "b/new.sh", OldPath: "a/old.sh"}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(base, []string{"a/old.sh"}) || !reflect.DeepEqual(head, []string{"b/new.sh"}) || whole {
		t.Fatalf("Select = %q, %q, %v; want [a/old.sh], [b/new.sh], false", base, head, whole)
	}
}

func TestSelectDeleteSelectsTheBaseSide(t *testing.T) {
	env := fakeEnv(t, map[string]string{"gone.sh": "shell"})
	base, head, _, err := Select(shellTool(), env, []gitx.Change{{Status: 'D', Path: "gone.sh"}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(base, []string{"gone.sh"}) || len(head) != 0 {
		t.Fatalf("Select = %q, %q; want [gone.sh] and no head file", base, head)
	}
}

func TestSelectNoClassChangeSelectsNothing(t *testing.T) {
	env := fakeEnv(t, map[string]string{"a.sql": "sql", "b.md": "markdown", "c": ""})
	base, head, whole, err := Select(shellTool(), env, []gitx.Change{{Status: 'M', Path: "a.sql"}, {Status: 'A', Path: "b.md"}, {Status: 'A', Path: "c"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(base) != 0 || len(head) != 0 || whole {
		t.Fatalf("Select = %q, %q, %v; want nothing", base, head, whole)
	}
}

func TestSelectReadsEachSidesClass(t *testing.T) {
	env := fakeEnv(t, nil)
	// The change reclassifies x: shell at the base, sql at the head.
	env.Classes = classesBy(func(side, _ string) string {
		if side == "base" {
			return "shell"
		}
		return "sql"
	})
	base, head, _, err := Select(shellTool(), env, []gitx.Change{{Status: 'M', Path: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(base, []string{"x"}) || len(head) != 0 {
		t.Fatalf("Select = %q, %q; want [x] at the base only", base, head)
	}
}

func TestTriggerSetsWhole(t *testing.T) {
	tool := &fakeTool{name: "tsc", pin: "5.9.3", triggers: []string{"package.json", "tsconfig*.json"}}
	env := fakeEnv(t, map[string]string{"packages/x/tsconfig.build.json": "json"})
	changes := []gitx.Change{{Status: 'M', Path: "packages/x/tsconfig.build.json"}}
	base, head, whole, err := Select(tool, env, changes)
	if err != nil {
		t.Fatal(err)
	}
	if !whole || len(base) != 0 || len(head) != 0 {
		t.Fatalf("Select = %q, %q, %v; want no file and whole", base, head, whole)
	}
	row := Execute(context.Background(), tool, env, changes)
	requireStatus(t, row, StatusRan)
	if !tool.ran("base") || !tool.ran("head") {
		t.Fatalf("a trigger change ran %v, want both sides", tool.calls)
	}
	// A renamed path's old name is a changed path too.
	_, _, whole, err = Select(tool, env, []gitx.Change{{Status: 'R', Path: "packages/x/other.txt", OldPath: "packages/x/package.json"}})
	if err != nil || !whole {
		t.Fatalf("a rename away from package.json: whole %v, %v; want whole", whole, err)
	}
}

func TestZeroInputsOnASideWithChangedFilesIsFailed(t *testing.T) {
	tool := shellTool()
	tool.run = func(_ context.Context, _ Env, side Side, _ Plan) (Result, error) {
		if side.Name == "head" {
			return Result{Version: "0.11.0", Inputs: 0}, nil
		}
		return Result{Version: "0.11.0", Inputs: 1}, nil
	}
	env := fakeEnv(t, map[string]string{"a.sh": "shell"})
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusFailed)
	requireReason(t, row, "head")
	requireReason(t, row, "read 0 inputs")
}

func TestZeroInputsOnASideWithNoFilesIsNotFailed(t *testing.T) {
	// A file the change adds: the base side holds no input, so it is never called.
	tool := shellTool()
	tool.run = func(_ context.Context, _ Env, side Side, _ Plan) (Result, error) {
		return Result{Version: "0.11.0", Inputs: len(side.Files), Findings: []diag.Finding{shFinding("new.sh", 0, "echo $1")}}, nil
	}
	env := fakeEnv(t, map[string]string{"new.sh": "shell"})
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'A', Path: "new.sh"}})
	requireStatus(t, row, StatusRan)
	if tool.ran("base") {
		t.Fatal("the base side, which holds no file of the change, was called")
	}
	if row.Inputs != [2]int{0, 1} || len(row.Delta.New) != 1 {
		t.Fatalf("Inputs %v, %d new; want [0 1] and 1 new", row.Inputs, len(row.Delta.New))
	}

	// A whole-tree tool whose units do not exist on the base side (a new module) reads 0 there.
	module := &fakeTool{name: "golangci-lint", pin: "2.15.0"}
	module.plan = func(context.Context, Env, []string, []string, bool) (Plan, error) {
		return Plan{Units: []string{"newmod/..."}}, nil
	}
	module.run = func(_ context.Context, _ Env, side Side, _ Plan) (Result, error) {
		return Result{Version: "2.15.0", Inputs: len(side.Files)}, nil
	}
	env = fakeEnv(t, map[string]string{"newmod/a.go": "go"})
	row = Execute(context.Background(), module, env, []gitx.Change{{Status: 'A', Path: "newmod/a.go"}})
	requireStatus(t, row, StatusRan)
	if row.Inputs != [2]int{0, 1} {
		t.Fatalf("Inputs = %v, want [0 1]", row.Inputs)
	}
}

// TestDeadlineIsFailed: the base side's Run, which its side's deadline ends, is FAILED with that
// deadline. It runs in a testing/synctest bubble for the reason
// TestSideDeadlineWaitsForTheRunsCleanupError gives.
func TestDeadlineIsFailed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tool := shellTool()
		tool.run = func(ctx context.Context, _ Env, _ Side, _ Plan) (Result, error) {
			<-ctx.Done()
			return Result{}, ctx.Err()
		}
		env := fakeEnv(t, map[string]string{"a.sh": "shell"})
		env.Deadline = 50 * time.Millisecond
		row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
		requireStatus(t, row, StatusFailed)
		if want := "base: did not end within 50ms"; row.Reason != want {
			t.Fatalf("Reason = %q, want %q", row.Reason, want)
		}
	})
}

// TestToolsOwnDeadlineReplacesTheEnvsDeadline: a tool that env.Deadlines names runs each side
// under that deadline: a side longer than env.Deadline and shorter than the tool's own is compared,
// and one longer than the tool's own is FAILED with it and compares nothing. A tool it does not
// name keeps env.Deadline. It runs in a testing/synctest bubble for the reason
// TestSideDeadlineWaitsForTheRunsCleanupError gives.
func TestToolsOwnDeadlineReplacesTheEnvsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := fakeEnv(t, map[string]string{"a.go": "go", "a.sh": "shell"})
		env.Deadline = 50 * time.Millisecond
		env.Deadlines = map[string]time.Duration{"golangci-lint": 200 * time.Millisecond}
		changes := []gitx.Change{{Status: 'M', Path: "a.go"}, {Status: 'M', Path: "a.sh"}}
		golangci := func(run func(ctx context.Context, side Side) (Result, error)) *fakeTool {
			tool := &fakeTool{name: "golangci-lint", pin: "2.15.0"}
			tool.plan = func(context.Context, Env, []string, []string, bool) (Plan, error) {
				return Plan{Units: []string{"."}}, nil
			}
			tool.run = func(ctx context.Context, _ Env, side Side, _ Plan) (Result, error) { return run(ctx, side) }
			return tool
		}

		slow := golangci(func(_ context.Context, side Side) (Result, error) {
			time.Sleep(100 * time.Millisecond)
			res := Result{Version: "2.15.0", Inputs: 1}
			if side.Name == "head" {
				res.Findings = []diag.Finding{{Tool: "golangci-lint", Rule: "errcheck", Path: "a.go", Message: "Error return value is not checked"}}
			}
			return res, nil
		})
		row := Execute(context.Background(), slow, env, changes)
		requireStatus(t, row, StatusRan)
		if row.Inputs != [2]int{1, 1} || len(row.Delta.New) != 1 {
			t.Fatalf("Inputs %v, %d new; want [1 1] and the head's 1 new finding", row.Inputs, len(row.Delta.New))
		}

		hung := golangci(func(ctx context.Context, _ Side) (Result, error) {
			<-ctx.Done()
			return Result{}, ctx.Err()
		})
		row = Execute(context.Background(), hung, env, changes)
		requireStatus(t, row, StatusFailed)
		if want := "base: did not end within 200ms"; row.Reason != want {
			t.Fatalf("Reason = %q, want %q", row.Reason, want)
		}
		if !reflect.DeepEqual(row.Delta, diag.Delta{}) || row.Inputs != [2]int{} {
			t.Fatalf("Delta %+v, Inputs %v; want no comparison from a side that did not end", row.Delta, row.Inputs)
		}
		if hung.ran("head") {
			t.Fatal("the head side ran after the base side did not end")
		}

		shell := shellTool()
		shell.run = func(ctx context.Context, _ Env, _ Side, _ Plan) (Result, error) {
			<-ctx.Done()
			return Result{}, ctx.Err()
		}
		row = Execute(context.Background(), shell, env, changes)
		requireStatus(t, row, StatusFailed)
		if want := "base: did not end within 50ms"; row.Reason != want {
			t.Fatalf("Reason = %q, want %q", row.Reason, want)
		}
	})
}

// TestRunThatIgnoresItsDeadlineIsAbandoned: a base Run that ignores its context is left behind
// once its side's deadline and sideAbandonAfter have passed, and the row names the deadline. It
// runs in a testing/synctest bubble for the reason TestSideDeadlineWaitsForTheRunsCleanupError
// gives.
func TestRunThatIgnoresItsDeadlineIsAbandoned(t *testing.T) {
	savedAbandon, savedSide := abandonAfter, sideAbandonAfter
	abandonAfter, sideAbandonAfter = 20*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { abandonAfter, sideAbandonAfter = savedAbandon, savedSide })
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		tool := shellTool()
		tool.run = func(context.Context, Env, Side, Plan) (Result, error) {
			<-release
			return Result{}, nil
		}
		env := fakeEnv(t, map[string]string{"a.sh": "shell"})
		env.Deadline = 30 * time.Millisecond
		done := make(chan Row, 1)
		go func() { done <- Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}}) }()
		select {
		case row := <-done:
			requireStatus(t, row, StatusFailed)
			if want := "base: did not end within 30ms"; row.Reason != want {
				t.Fatalf("Reason = %q, want %q", row.Reason, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Execute waited for a Run that ignores its context")
		}
	})
}

// TestSideDeadlineWaitsForTheRunsCleanupError: a Run that returns its own error some time after
// its side's deadline, later than abandonAfter and sooner than sideAbandonAfter, reaches the row
// with that error. It runs in a testing/synctest bubble, whose clock moves only while every
// goroutine of the bubble is durably blocked: the Plan runs under the side's deadline too, so on
// the machine's clock a loaded machine could end the Plan's deadline rather than the Run's.
func TestSideDeadlineWaitsForTheRunsCleanupError(t *testing.T) {
	savedAbandon, savedSide := abandonAfter, sideAbandonAfter
	abandonAfter, sideAbandonAfter = 20*time.Millisecond, time.Minute
	t.Cleanup(func() { abandonAfter, sideAbandonAfter = savedAbandon, savedSide })
	synctest.Test(t, func(t *testing.T) {
		tool := shellTool()
		tool.run = func(ctx context.Context, _ Env, _ Side, _ Plan) (Result, error) {
			<-ctx.Done()
			time.Sleep(100 * time.Millisecond)
			return Result{}, errors.New("cleanup x: its tails")
		}
		env := fakeEnv(t, map[string]string{"a.sh": "shell"})
		env.Deadline = 200 * time.Millisecond
		row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
		requireStatus(t, row, StatusFailed)
		if want := "base: did not end within 200ms: cleanup x: its tails"; row.Reason != want {
			t.Fatalf("Reason = %q, want %q", row.Reason, want)
		}
		if !tool.ran("base") {
			t.Fatalf("the base side did not run: %v", tool.calls)
		}
	})
}

// TestRunThatIgnoresTheReportsDeadlineIsAbandonedSoon: once the report's context has ended, a Run
// that ignores its context is left behind after abandonAfter, not sideAbandonAfter, whether the
// report's context ends first or ends while within waits on the side's own deadline, and the row
// names the report's cause. The Run records whether the report's context had ended when its own
// context did, so each subtest fails unless its order held. Each subtest runs in a testing/synctest
// bubble, whose clock moves only while every goroutine of the bubble is durably blocked: the
// report's deadline also covers the configs and the Plan, and the side's deadline the Plan, so on
// the machine's clock a loaded machine could spend either before the base side's Run starts.
func TestRunThatIgnoresTheReportsDeadlineIsAbandonedSoon(t *testing.T) {
	savedAbandon, savedSide := abandonAfter, sideAbandonAfter
	abandonAfter, sideAbandonAfter = 20*time.Millisecond, time.Minute
	t.Cleanup(func() { abandonAfter, sideAbandonAfter = savedAbandon, savedSide })
	for _, order := range []struct {
		name         string
		side, report time.Duration
		reportFirst  bool
	}{
		{"the report's context ends first", time.Minute, 30 * time.Millisecond, true},
		{"the side's deadline ends first", 200 * time.Millisecond, time.Second, false},
	} {
		t.Run(order.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reportCtx, cancel := context.WithTimeoutCause(context.Background(), order.report, errors.New("the report's 14m0s deadline passed"))
				defer cancel()
				release := make(chan struct{})
				t.Cleanup(func() { close(release) })
				reportEnded := make(chan bool, 1)
				tool := shellTool()
				tool.run = func(ctx context.Context, _ Env, _ Side, _ Plan) (Result, error) {
					<-ctx.Done()
					reportEnded <- reportCtx.Err() != nil
					<-release
					return Result{}, nil
				}
				env := fakeEnv(t, map[string]string{"a.sh": "shell"})
				env.Deadline = order.side
				done := make(chan Row, 1)
				go func() { done <- Execute(reportCtx, tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}}) }()
				select {
				case row := <-done:
					requireStatus(t, row, StatusFailed)
					if want := "base: the report's 14m0s deadline passed"; row.Reason != want {
						t.Fatalf("Reason = %q, want %q", row.Reason, want)
					}
					if !tool.ran("base") {
						t.Fatalf("the base side did not run: %v", tool.calls)
					}
					// Execute has returned, so within has cancelled the Run's context, and the Run has
					// sent or is about to send.
					if ended := <-reportEnded; ended != order.reportFirst {
						t.Fatalf("the report's context had ended (%v) when the Run's context ended, want %v", ended, order.reportFirst)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("Execute waited toward sideAbandonAfter for a Run that ignores the report's deadline")
				}
			})
		})
	}
}

// TestReportContextEndingNamesItsCause: the base side's Run, which the report's context ends, is
// FAILED with the report's cause. It runs in a testing/synctest bubble for the reason
// TestRunThatIgnoresTheReportsDeadlineIsAbandonedSoon gives.
func TestReportContextEndingNamesItsCause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tool := shellTool()
		tool.run = func(ctx context.Context, _ Env, _ Side, _ Plan) (Result, error) {
			<-ctx.Done()
			return Result{}, ctx.Err()
		}
		env := fakeEnv(t, map[string]string{"a.sh": "shell"})
		ctx, cancel := context.WithTimeoutCause(context.Background(), 30*time.Millisecond, errors.New("the report's 14m0s deadline passed"))
		defer cancel()
		row := Execute(ctx, tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
		requireStatus(t, row, StatusFailed)
		if want := "base: the report's 14m0s deadline passed"; row.Reason != want {
			t.Fatalf("Reason = %q, want %q", row.Reason, want)
		}
	})
}

func TestUnreadableIsFailedWithItsReason(t *testing.T) {
	tool := shellTool()
	tool.run = func(_ context.Context, _ Env, side Side, _ Plan) (Result, error) {
		if side.Name == "head" {
			return Result{}, &Unreadable{Reason: "shellcheck exited 3: unknown option"}
		}
		return Result{Version: "0.11.0", Inputs: 1}, nil
	}
	env := fakeEnv(t, map[string]string{"a.sh": "shell"})
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusFailed)
	requireReason(t, row, "shellcheck exited 3: unknown option")

	// Any other error is FAILED with its text, and so is a Plan's.
	tool.run = func(context.Context, Env, Side, Plan) (Result, error) {
		return Result{}, errors.New("exec: docker: not found")
	}
	row = Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusFailed)
	requireReason(t, row, "exec: docker: not found")
	tool.plan = func(context.Context, Env, []string, []string, bool) (Plan, error) {
		return Plan{}, &Unreadable{Reason: "a.go is in no module"}
	}
	row = Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusFailed)
	requireReason(t, row, "a.go is in no module")
}

func TestVersionOtherThanThePinIsFailed(t *testing.T) {
	tool := shellTool()
	tool.run = func(_ context.Context, _ Env, side Side, _ Plan) (Result, error) {
		return Result{Version: "0.10.0", Inputs: len(side.Files)}, nil
	}
	env := fakeEnv(t, map[string]string{"a.sh": "shell"})
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusFailed)
	requireReason(t, row, "0.10.0")
	requireReason(t, row, "0.11.0")
}

// TestPlanWithNoPinIsFailed: the plan names the version each side must be at, so a plan that
// names none can hold no side to anything.
func TestPlanWithNoPinIsFailed(t *testing.T) {
	tool := &fakeTool{name: "shellcheck"}
	env := fakeEnv(t, map[string]string{"a.sh": "shell"})
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusFailed)
	requireReason(t, row, "plan: no pin")
	if tool.ran("base") || tool.ran("head") {
		t.Fatalf("a side ran with no pin: %v", tool.calls)
	}
}

func TestFindingOnAPathOutsideTheToolsClassesIsDroppedAndCounted(t *testing.T) {
	tool := shellTool()
	tool.run = func(_ context.Context, _ Env, side Side, _ Plan) (Result, error) {
		if side.Name == "base" {
			return Result{Version: "0.11.0", Inputs: 1}, nil
		}
		return Result{Version: "0.11.0", Inputs: 1, Findings: []diag.Finding{
			shFinding("a.sh", 0, "echo $1"),
			shFinding("README.md", 0, "a line of a guide"),
			shFinding("../outside.sh", 0, "echo $2"),
			shFinding("", 0, "no path"),
		}}, nil
	}
	env := fakeEnv(t, map[string]string{"a.sh": "shell", "README.md": "markdown"})
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusRan)
	if row.Dropped != 3 || len(row.Delta.New) != 1 || row.Delta.New[0].Path != "a.sh" {
		t.Fatalf("Dropped %d, New %+v; want 3 dropped and the one finding on a.sh new", row.Dropped, row.Delta.New)
	}
}

func TestExecuteFillsAnchorsFromEachSide(t *testing.T) {
	tool := shellTool()
	tool.run = func(_ context.Context, _ Env, side Side, _ Plan) (Result, error) {
		return Result{Version: "0.11.0", Inputs: 1, Findings: []diag.Finding{shFinding("a.sh", 1, "")}}, nil
	}
	env := fakeEnv(t, map[string]string{"a.sh": "shell"})
	testgit.Write(t, env.BaseRoot, map[string]string{"a.sh": "rm $old\n"})
	testgit.Write(t, env.HeadRoot, map[string]string{"a.sh": "  cp $new .\n"})
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusRan)
	if len(row.Delta.New) != 1 || len(row.Delta.Fixed) != 1 || len(row.Delta.Unchanged) != 0 {
		t.Fatalf("Delta = %+v; want the line's new text new and its old text fixed", row.Delta)
	}
	if row.Delta.New[0].Anchor != "cp $new ." || row.Delta.Fixed[0].Anchor != "rm $old" {
		t.Fatalf("anchors new %q, fixed %q; want each side's trimmed line", row.Delta.New[0].Anchor, row.Delta.Fixed[0].Anchor)
	}
}

func TestExecuteMatchesFindingsAcrossARename(t *testing.T) {
	tool := shellTool()
	tool.run = func(_ context.Context, _ Env, side Side, _ Plan) (Result, error) {
		return Result{Version: "0.11.0", Inputs: 1, Findings: []diag.Finding{shFinding(side.Files[0], 0, "echo $1")}}, nil
	}
	env := fakeEnv(t, map[string]string{"old.sh": "shell", "new.sh": "shell"})
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'R', Path: "new.sh", OldPath: "old.sh"}})
	requireStatus(t, row, StatusRan)
	if len(row.Delta.Unchanged) != 1 || len(row.Delta.New)+len(row.Delta.Fixed) != 0 {
		t.Fatalf("Delta = %+v; want the renamed file's finding unchanged", row.Delta)
	}
}

func TestDeletedFileIsListedInTheRow(t *testing.T) {
	tool := shellTool()
	tool.run = func(_ context.Context, _ Env, side Side, _ Plan) (Result, error) {
		return Result{Version: "0.11.0", Inputs: 1, Findings: []diag.Finding{shFinding("gone.sh", 0, "echo $1")}}, nil
	}
	env := fakeEnv(t, map[string]string{"gone.sh": "shell", "notes.md": "markdown"})
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'D', Path: "gone.sh"}, {Status: 'D', Path: "notes.md"}})
	requireStatus(t, row, StatusRan)
	if !reflect.DeepEqual(row.Deleted, []string{"gone.sh"}) || len(row.Delta.Fixed) != 1 {
		t.Fatalf("Deleted %q, Fixed %+v; want [gone.sh] and its finding fixed", row.Deleted, row.Delta.Fixed)
	}
}

func TestWholeTreeToolWithoutABaseWorktreeIsFailed(t *testing.T) {
	tool := &fakeTool{name: "golangci-lint", pin: "2.15.0"}
	tool.plan = func(context.Context, Env, []string, []string, bool) (Plan, error) {
		return Plan{Units: []string{"./pkg"}}, nil
	}
	env := fakeEnv(t, map[string]string{"pkg/a.go": "go"})
	env.BaseRoot = ""
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "pkg/a.go"}})
	requireStatus(t, row, StatusFailed)
	requireReason(t, row, "no base worktree")
	if tool.ran("base") {
		t.Fatal("the base side ran with no base worktree")
	}
}

// ryl's configuration in these tests: the fake ryl reports truthy only while its configuration
// enables the rule, as the real one does.
const (
	truthyOn  = "[lint.rules]\ntruthy = \"enable\"\n"
	truthyOff = "[lint.rules]\ntruthy = \"disable\"\n"
)

func fakeRyl(t *testing.T) *fakeTool {
	return &fakeTool{
		name: "ryl", pin: "0.30.0", configs: []string{".ryl.toml"},
		run: func(_ context.Context, env Env, side Side, _ Plan) (Result, error) {
			path, err := env.Config(".ryl.toml")
			if err != nil {
				return Result{}, &Unreadable{Reason: err.Error()}
			}
			config, err := os.ReadFile(path)
			if err != nil {
				return Result{}, &Unreadable{Reason: err.Error()}
			}
			res := Result{Version: "0.30.0", Inputs: len(side.Files)}
			for _, p := range side.Files {
				content, err := os.ReadFile(filepath.Join(side.Root, filepath.FromSlash(p)))
				if err != nil {
					return Result{}, err
				}
				for i, line := range strings.Split(string(content), "\n") {
					if string(config) == truthyOn && strings.HasSuffix(line, ": yes") {
						res.Findings = append(res.Findings, diag.Finding{Tool: "ryl", Rule: "truthy", Path: p, Line: i + 1, Message: "truthy value should be one of [false, true]"})
					}
				}
			}
			return res, nil
		},
	}
}

// gitEnv commits base and then head into a new repository and returns the Env NewEnv makes for
// them, with the changes between the two.
func gitEnv(t *testing.T, base, head map[string]string, remove []string) (Env, []gitx.Change) {
	t.Helper()
	repo := testgit.Init(t, base)
	baseSHA := testgit.Git(t, repo, "rev-parse", "HEAD")
	headSHA := testgit.Commit(t, repo, head, remove, "head")
	env, err := NewEnv(context.Background(), repo, baseSHA, headSHA, t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	changes, err := gitx.Changes(context.Background(), repo, baseSHA, headSHA)
	if err != nil {
		t.Fatal(err)
	}
	return env, changes
}

const yamlClass = "*.yaml quality-class=yaml\n*.toml quality-class=toml\n"

func TestConfigurationIsReadFromTheBase(t *testing.T) {
	// The head turns off the rule that its own new line breaks.
	env, changes := gitEnv(t,
		map[string]string{".gitattributes": yamlClass, ".ryl.toml": truthyOn, "a.yaml": "a: 1\n"},
		map[string]string{".ryl.toml": truthyOff, "a.yaml": "a: 1\non: yes\n"}, nil)
	row := Execute(context.Background(), fakeRyl(t), env, changes)
	requireStatus(t, row, StatusRan)
	if len(row.Delta.New) != 1 || row.Delta.New[0].Anchor != "on: yes" {
		t.Fatalf("New = %+v; want the head's truthy finding new, under the base's configuration", row.Delta.New)
	}
	if len(row.ConfigNew) != 0 {
		t.Fatalf("ConfigNew = %q, want none: the base holds .ryl.toml", row.ConfigNew)
	}
}

func TestConfigurationNewInTheHeadIsUsedAndNamed(t *testing.T) {
	env, changes := gitEnv(t,
		map[string]string{".gitattributes": yamlClass, "a.yaml": "on: yes\n"},
		map[string]string{".ryl.toml": truthyOn, "a.yaml": "on: yes\nb: 1\n"}, nil)
	path, headCopy, err := env.ConfigSource(".ryl.toml")
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || !headCopy || string(data) != truthyOn {
		t.Fatalf("Config(.ryl.toml) reads %q from %s (head copy %v, err %v), want the head commit's copy", data, path, headCopy, err)
	}
	row := Execute(context.Background(), fakeRyl(t), env, changes)
	requireStatus(t, row, StatusRan)
	if !reflect.DeepEqual(row.ConfigNew, []string{".ryl.toml"}) {
		t.Fatalf("ConfigNew = %q, want [.ryl.toml]", row.ConfigNew)
	}
	// Both sides read the head's copy, so the finding both hold is unchanged.
	if len(row.Delta.Unchanged) != 1 || len(row.Delta.New)+len(row.Delta.Fixed) != 0 {
		t.Fatalf("Delta = %+v; want one unchanged finding", row.Delta)
	}
}

func TestConfigurationInNeitherSideIsFailed(t *testing.T) {
	env, changes := gitEnv(t,
		map[string]string{".gitattributes": yamlClass, "a.yaml": "a: 1\n"},
		map[string]string{"a.yaml": "a: 2\n"}, nil)
	tool := fakeRyl(t)
	row := Execute(context.Background(), tool, env, changes)
	requireStatus(t, row, StatusFailed)
	if len(tool.calls) != 0 {
		t.Fatalf("the tool was called with no configuration: %v", tool.calls)
	}
	if want := "the configuration file .ryl.toml is in neither the base nor the head"; row.Reason != want {
		t.Fatalf("configuration failure = %q, want the original error %q", row.Reason, want)
	}
}

func TestBaseFilesAreWrittenUnderTempWithoutABaseWorktree(t *testing.T) {
	env, changes := gitEnv(t,
		map[string]string{".gitattributes": "*.sh quality-class=shell\n", "dir/a b.sh": "echo base\n", "gone.sh": "echo gone\n"},
		map[string]string{"dir/a b.sh": "echo head\n"}, []string{"gone.sh"})
	tool := shellTool()
	seen := map[string]string{}
	tool.run = func(_ context.Context, _ Env, side Side, _ Plan) (Result, error) {
		for _, p := range side.Files {
			content, err := os.ReadFile(filepath.Join(side.Root, filepath.FromSlash(p)))
			if err != nil {
				return Result{}, err
			}
			seen[side.Name+" "+side.Root+" "+p] = string(content)
		}
		return Result{Version: "0.11.0", Inputs: len(side.Files)}, nil
	}
	row := Execute(context.Background(), tool, env, changes)
	requireStatus(t, row, StatusRan)
	baseRoot := filepath.Join(env.Temp, "shellcheck-base")
	want := map[string]string{
		"base " + baseRoot + " dir/a b.sh":     "echo base\n",
		"base " + baseRoot + " gone.sh":        "echo gone\n",
		"head " + env.HeadRoot + " dir/a b.sh": "echo head\n",
	}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("the tool read %q, want %q", seen, want)
	}
}
