package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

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

func TestDeadlineIsFailed(t *testing.T) {
	tool := shellTool()
	tool.run = func(ctx context.Context, _ Env, _ Side, _ Plan) (Result, error) {
		<-ctx.Done()
		return Result{}, ctx.Err()
	}
	env := fakeEnv(t, map[string]string{"a.sh": "shell"})
	env.Deadline = 50 * time.Millisecond
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusFailed)
	requireReason(t, row, "did not end within 50ms")
}

func TestDeadlineKeepsTheActiveCommand(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"output", "empty"} {
		t.Run(mode, func(t *testing.T) {
			env := fakeEnv(t, map[string]string{"a.sh": "shell"})
			env.Deadline = time.Second
			const phase = "golangciRunCall 2/3"
			tool := shellTool()
			tool.run = func(ctx context.Context, _ Env, side Side, _ Plan) (Result, error) {
				SetPhase(ctx, phase+" in "+side.Root)
				cmd := exec.CommandContext(ctx, bin, "-test.run=^TestDeadlineCommandChild$")
				cmd.Dir = side.Root
				cmd.Env = append(os.Environ(), "QUALITY_DEADLINE_COMMAND_CHILD="+mode)
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				err := cmd.Run()
				if ctx.Err() == nil {
					return Result{}, fmt.Errorf("deadline child ended before cancellation: %v", err)
				}
				return Result{}, &CommandCanceled{
					Args: cmd.Args, Dir: cmd.Dir, Err: ctx.Err(),
					Stdout: stdout.String(), Stderr: stderr.String(),
				}
			}
			row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
			requireStatus(t, row, StatusFailed)
			if !strings.HasPrefix(row.Reason, "base: did not end within 1s (") {
				t.Fatalf("deadline prefix changed: %q", row.Reason)
			}
			for _, part := range []string{phase, bin, "-test.run=^TestDeadlineCommandChild$", env.BaseRoot} {
				requireReason(t, row, part)
			}
			if len(row.Reason) > 14*1024 || !utf8.ValidString(row.Reason) || strings.ContainsAny(row.Reason, "\r\n\t\x00\x1b") {
				t.Fatalf("unbounded or unsanitized reason: %q", row.Reason)
			}
			if mode == "empty" {
				requireReason(t, row, "no output")
			} else {
				for _, part := range []string{"stdout one|two", "stderr first", "second <line>"} {
					requireReason(t, row, part)
				}
			}
		})
	}
	t.Run("child ignores cancellation beyond grace", func(t *testing.T) {
		saved := abandonAfter
		abandonAfter = 20 * time.Millisecond
		defer func() { abandonAfter = saved }()
		input, release, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer input.Close()
		cmd := exec.Command(bin, "-test.run=^TestDeadlineCommandChild$")
		cmd.Env = append(os.Environ(), "QUALITY_DEADLINE_COMMAND_CHILD=ignore")
		cmd.Stdin = input
		started := make(chan error, 1)
		ended := make(chan error, 1)
		t.Cleanup(func() {
			if err := release.Close(); err != nil {
				t.Error(err)
			}
			select {
			case err := <-started:
				if err != nil {
					t.Error(err)
					return
				}
			case <-time.After(10 * time.Second):
				t.Error("the child did not start")
				return
			}
			select {
			case err := <-ended:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(10 * time.Second):
				if err := cmd.Process.Kill(); err != nil {
					t.Error(err)
				}
				<-ended
				t.Error("the child did not end after its input closed")
			}
		})
		tool := shellTool()
		tool.run = func(ctx context.Context, _ Env, side Side, _ Plan) (Result, error) {
			SetPhase(ctx, "golangciInstall in "+side.Root)
			err := cmd.Start()
			started <- err
			if err == nil {
				err = cmd.Wait()
				ended <- err
			}
			return Result{}, err
		}
		env := fakeEnv(t, map[string]string{"a.sh": "shell"})
		env.Deadline = time.Second
		row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
		requireStatus(t, row, StatusFailed)
		for _, part := range []string{"base: did not end within 1s", "golangciInstall", env.BaseRoot, "abandoned after grace"} {
			requireReason(t, row, part)
		}
	})
}

func TestDeadlineCommandChild(t *testing.T) {
	mode := os.Getenv("QUALITY_DEADLINE_COMMAND_CHILD")
	if mode == "" {
		return
	}
	if mode == "ignore" {
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
	if mode == "output" {
		if _, err := fmt.Fprint(os.Stdout, "stdout one|two\n"); err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprint(os.Stderr, "stderr first\r\nsecond <line>\t\x00\x1b\xff\n"); err != nil {
			t.Fatal(err)
		}
	}
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	<-timer.C
}

func TestWithinKeepsCancellationIdentity(t *testing.T) {
	stopped := &CommandCanceled{Args: []string{"child"}, Dir: "/work", Err: context.DeadlineExceeded}
	_, err := within(context.Background(), 30*time.Millisecond, func(ctx context.Context) (Result, error) {
		<-ctx.Done()
		return Result{}, stopped
	})
	var got *CommandCanceled
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &got) || got != stopped {
		t.Fatalf("within returned %v, want the original cancellation and its context error", err)
	}
}

func TestDeadlinePhaseIsLocalToEachSide(t *testing.T) {
	tool := shellTool()
	tool.run = func(ctx context.Context, _ Env, side Side, _ Plan) (Result, error) {
		if side.Name == "base" {
			SetPhase(ctx, "base-only phase")
			return Result{Version: "0.11.0", Inputs: 1}, nil
		}
		<-ctx.Done()
		return Result{}, ctx.Err()
	}
	env := fakeEnv(t, map[string]string{"a.sh": "shell"})
	env.Deadline = 30 * time.Millisecond
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusFailed)
	requireReason(t, row, "head: did not end within 30ms")
	if strings.Contains(row.Reason, "base-only phase") {
		t.Fatalf("the head retained the base's phase: %q", row.Reason)
	}
}

func TestDeadlineKeepsLateUnreadableDetail(t *testing.T) {
	tool := shellTool()
	tool.run = func(ctx context.Context, _ Env, _ Side, _ Plan) (Result, error) {
		SetPhase(ctx, "golangciUnread")
		<-ctx.Done()
		return Result{}, &Unreadable{Reason: "go list ended after cancellation"}
	}
	env := fakeEnv(t, map[string]string{"a.sh": "shell"})
	env.Deadline = 30 * time.Millisecond
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusFailed)
	for _, part := range []string{"base: did not end within 30ms", "golangciUnread", "go list ended after cancellation"} {
		requireReason(t, row, part)
	}
}

func TestCancellationDetailIsBoundedAndSafe(t *testing.T) {
	stopped := &CommandCanceled{
		Args:   []string{strings.Repeat("command\xff\n|", 2000), strings.Repeat("arg", 2000)},
		Dir:    strings.Repeat("dir\xff\n|", 2000),
		Stdout: strings.Repeat("out\xff\n|", 2000),
		Stderr: strings.Repeat("err\xff\r\x1b|", 2000),
		Err:    context.DeadlineExceeded,
	}
	detail := stopped.Error()
	if len(detail) > 12*1024 || !utf8.ValidString(detail) || strings.ContainsAny(detail, "\x00\r\n\t\x1b") {
		t.Fatalf("unbounded or unsanitized command detail (%d bytes): %q", len(detail), detail)
	}
	if !errors.Is(stopped, context.DeadlineExceeded) {
		t.Fatal("bounded diagnostic lost its context error")
	}
	_, err := within(context.Background(), 30*time.Millisecond, func(ctx context.Context) (Result, error) {
		SetPhase(ctx, strings.Repeat("phase\xff\n|", 2000))
		<-ctx.Done()
		return Result{}, stopped
	})
	if len(err.Error()) > 14*1024 || !utf8.ValidString(err.Error()) || strings.ContainsAny(err.Error(), "\x00\r\n\t\x1b") {
		t.Fatalf("unbounded or unsanitized deadline detail (%d bytes): %q", len(err.Error()), err)
	}
}

func TestRunThatIgnoresItsDeadlineIsAbandoned(t *testing.T) {
	saved := abandonAfter
	abandonAfter = 20 * time.Millisecond
	t.Cleanup(func() { abandonAfter = saved })
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	tool := shellTool()
	tool.run = func(ctx context.Context, _ Env, _ Side, _ Plan) (Result, error) {
		SetPhase(ctx, "golangciCalls")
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
		requireReason(t, row, "did not end within 30ms")
		requireReason(t, row, "golangciCalls: abandoned after grace")
	case <-time.After(10 * time.Second):
		t.Fatal("Execute waited for a Run that ignores its context")
	}
}

func TestReportContextEndingNamesItsCause(t *testing.T) {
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
	requireReason(t, row, "the report's 14m0s deadline passed")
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
	requireReason(t, row, ".ryl.toml")
	if len(tool.calls) != 0 {
		t.Fatalf("the tool was called with no configuration: %v", tool.calls)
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
