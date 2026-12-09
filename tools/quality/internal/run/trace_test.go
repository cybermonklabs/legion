package run

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/gitx"
)

// lockedBuffer is a log's output that a stage left running can still write to while the test
// reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// traceLog sends the standard logger, which the trace writes to, into a buffer until the test
// ends, and returns a reader of the trace's records there, each without the logger's time and
// the "quality: trace " before it.
func traceLog(t *testing.T) func() []string {
	t.Helper()
	buf := &lockedBuffer{}
	saved := log.Writer()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(saved) })
	return func() []string {
		var records []string
		for _, line := range strings.Split(buf.String(), "\n") {
			if _, record, ok := strings.Cut(line, "quality: trace "); ok {
				records = append(records, record)
			}
		}
		return records
	}
}

// oneRecord is the one record that starts with prefix.
func oneRecord(t *testing.T, records []string, prefix string) string {
	t.Helper()
	var found []string
	for _, r := range records {
		if strings.HasPrefix(r, prefix) {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d records start with %q, want 1; the trace:\n%s", len(found), prefix, strings.Join(records, "\n"))
	}
	return found[0]
}

func requireFields(t *testing.T, record string, fields ...string) {
	t.Helper()
	for _, f := range fields {
		if !strings.Contains(record+" ", " "+f+" ") {
			t.Errorf("record %q does not hold %s", record, f)
		}
	}
}

// A side its own deadline ends: the stage's records give that deadline, and say that the stage's
// context ended at it while the report's stayed open.
func TestStageTraceNamesTheStagesOwnDeadline(t *testing.T) {
	records := traceLog(t)
	tool := shellTool()
	tool.run = func(ctx context.Context, _ Env, _ Side, _ Plan) (Result, error) {
		<-ctx.Done()
		return Result{}, ctx.Err()
	}
	env := fakeEnv(t, map[string]string{"a.sh": "shell"})
	env.Deadline = 50 * time.Millisecond
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusFailed)
	got := records()
	requireFields(t, oneRecord(t, got, "stage-end tool=shellcheck stage=plan "), "failed=false", "ctx_stage=open", "ctx_report=open")
	start := oneRecord(t, got, "stage-start tool=shellcheck stage=base ")
	requireFields(t, start, "deadline_ms=50")
	if strings.Contains(start, "report_left_ms=") {
		t.Errorf("stage-start %q gives the time left of a report context that has no deadline", start)
	}
	requireFields(t, oneRecord(t, got, "stage-end tool=shellcheck stage=base "), "failed=true", "abandoned=false", "ctx_stage=deadline", "ctx_report=open")
}

// A side the report's deadline ends: the records say the report's context ended, give its time
// left at the stage's start, and hold no word of its cause.
func TestStageTraceNamesTheReportsDeadline(t *testing.T) {
	records := traceLog(t)
	tool := shellTool()
	tool.run = func(ctx context.Context, _ Env, _ Side, _ Plan) (Result, error) {
		<-ctx.Done()
		return Result{}, ctx.Err()
	}
	env := fakeEnv(t, map[string]string{"a.sh": "shell"})
	const cause = "the report's deadline passed, cause-marker-7d1e"
	ctx, cancel := context.WithTimeoutCause(context.Background(), 50*time.Millisecond, errors.New(cause))
	defer cancel()
	row := Execute(ctx, tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusFailed)
	requireReason(t, row, cause)
	got := records()
	start := oneRecord(t, got, "stage-start tool=shellcheck stage=base ")
	requireFields(t, start, "deadline_ms=60000")
	if !strings.Contains(start, " report_left_ms=") {
		t.Errorf("stage-start %q does not give the report context's time left", start)
	}
	requireFields(t, oneRecord(t, got, "stage-end tool=shellcheck stage=base "), "failed=true", "ctx_stage=deadline", "ctx_report=deadline")
	for _, r := range got {
		if strings.Contains(r, "cause-marker-7d1e") {
			t.Errorf("record %q holds the report context's cause", r)
		}
	}
}

// A stage within abandons names each command it started that is still running, by its work, and
// none that ended.
func TestAbandonedStageNamesEachCommandStillRunning(t *testing.T) {
	saved := abandonAfter
	abandonAfter = 20 * time.Millisecond
	t.Cleanup(func() { abandonAfter = saved })
	records := traceLog(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	tool := shellTool()
	tool.run = func(ctx context.Context, _ Env, side Side, _ Plan) (Result, error) {
		TraceCommand(ctx, Work{Step: "check", Program: "packages/quick/tsconfig.json"}, side.Root).End(CommandEnd{Started: true, Exit: 0})
		TraceCommand(ctx, Work{Step: "check", Program: "packages/slow/tsconfig.json"}, side.Root)
		<-release
		return Result{}, nil
	}
	env := fakeEnv(t, map[string]string{"a.sh": "shell"})
	env.Deadline = 30 * time.Millisecond
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusFailed)
	got := records()
	requireFields(t, oneRecord(t, got, "stage-end tool=shellcheck stage=base "), "failed=true", "abandoned=true", "ctx_stage=deadline", "ctx_report=open")
	unfinished := oneRecord(t, got, "command-unfinished ")
	requireFields(t, unfinished, "tool=shellcheck", "stage=base", "step=check", "tree=base", `program="packages/slow/tsconfig.json"`)
	op, _, _ := strings.Cut(strings.TrimPrefix(unfinished, "command-unfinished "), " ")
	requireFields(t, oneRecord(t, got, "command-start "+op+" "), `program="packages/slow/tsconfig.json"`)
	quick := oneRecord(t, got, "command-end ")
	requireFields(t, quick, `program="packages/quick/tsconfig.json"`, "finished=true")
}

// The trace is the report's: a command started outside a stage of Execute, as the replay's
// ShellCheck is, writes no record.
func TestCommandOutsideAStageHasNoTrace(t *testing.T) {
	records := traceLog(t)
	c := TraceCommand(context.Background(), Work{Step: "lint"}, t.TempDir())
	if c != nil {
		t.Fatal("TraceCommand outside a stage returned a trace")
	}
	c.End(CommandEnd{Started: true, Exit: 0})
	if got := records(); len(got) != 0 {
		t.Fatalf("a command outside a stage wrote the records %q", got)
	}
}

// A command's records name the side whose tree holds its directory, and write no directory. A
// side's root that is a symbolic link holds a directory under the root as given and one under the
// root with its links resolved, where golangciInventory starts go list.
func TestCommandTraceNamesTheSideWhoseTreeHoldsItsDirectory(t *testing.T) {
	records := traceLog(t)
	env := fakeEnv(t, map[string]string{"a.sh": "shell"})
	link := filepath.Join(t.TempDir(), "head")
	if err := os.Symlink(env.HeadRoot, link); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatal(err)
	}
	env.HeadRoot = link
	tool := shellTool()
	tool.run = func(ctx context.Context, env Env, side Side, _ Plan) (Result, error) {
		for _, dir := range []string{filepath.Join(side.Root, "packages", "x"), env.BaseRoot, env.Temp, filepath.Join(resolved, "packages", "y")} {
			TraceCommand(ctx, Work{Step: "lint"}, dir).End(CommandEnd{Started: true, Exit: 0})
		}
		return Result{Version: "0.11.0", Inputs: len(side.Files)}, nil
	}
	row := Execute(context.Background(), tool, env, []gitx.Change{{Status: 'A', Path: "a.sh"}})
	requireStatus(t, row, StatusRan)
	var trees []string
	for _, r := range records() {
		if !strings.HasPrefix(r, "command-start ") {
			continue
		}
		requireFields(t, r, "tool=shellcheck", "stage=head", "step=lint")
		for _, dir := range []string{env.HeadRoot, resolved, env.BaseRoot, env.Temp} {
			if strings.Contains(r, dir) {
				t.Errorf("record %q writes the directory %s", r, dir)
			}
		}
		_, tree, _ := strings.Cut(r, " tree=")
		trees = append(trees, tree)
	}
	if strings.Join(trees, ",") != "head,base,other,head" {
		t.Fatalf("the commands' trees are %q, want head, base, other and head", trees)
	}
}

// A command finished only where its child exited with a status of its own while its context was
// open: not where a signal ended the child or it never started, and not where the command's
// context had ended, whatever its child did.
func TestCommandFinishedOnlyWhereItsChildExitedUnderAnOpenContext(t *testing.T) {
	records := traceLog(t)
	ends := []CommandEnd{
		{Started: true, Exit: 0},
		{Started: true, Exit: 3},
		{Started: true, Exit: -1, Signal: 9},
		{Started: false, Exit: -1},
		{Started: true, Exit: 0, ContextErr: context.DeadlineExceeded},
	}
	tool := shellTool()
	tool.run = func(ctx context.Context, _ Env, side Side, _ Plan) (Result, error) {
		for _, end := range ends {
			TraceCommand(ctx, Work{Step: "lint"}, side.Root).End(end)
		}
		return Result{Version: "0.11.0", Inputs: len(side.Files)}, nil
	}
	row := Execute(context.Background(), tool, fakeEnv(t, map[string]string{"a.sh": "shell"}), []gitx.Change{{Status: 'A', Path: "a.sh"}})
	requireStatus(t, row, StatusRan)
	var finished []string
	for _, r := range records() {
		if _, rest, ok := strings.Cut(r, " finished="); ok && strings.HasPrefix(r, "command-end ") {
			value, _, _ := strings.Cut(rest, " ")
			finished = append(finished, value)
		}
	}
	if got := strings.Join(finished, ","); got != "true,true,false,false,false" {
		t.Fatalf("the commands' finished are %q, want true for the exits 0 and 3, and false for the signal, the child that never started and the exit past its context", got)
	}
}
