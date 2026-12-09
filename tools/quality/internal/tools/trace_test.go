package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// traceTool is a Tool of name whose Plan pins "1" and whose Run calls work in the side.
type traceTool struct {
	name string
	work func(ctx context.Context, side run.Side) error
}

func (t traceTool) Name() string     { return t.name }
func (traceTool) Triggers() []string { return nil }
func (traceTool) Configs() []string  { return nil }

func (traceTool) Plan(context.Context, run.Env, []string, []string, bool) (run.Plan, error) {
	return run.Plan{Pin: "1"}, nil
}

func (t traceTool) Run(ctx context.Context, _ run.Env, side run.Side, _ run.Plan) (run.Result, error) {
	if err := t.work(ctx, side); err != nil {
		return run.Result{}, err
	}
	return run.Result{Version: "1", Inputs: len(side.Files)}, nil
}

// traceEnv is the Env of a report whose head is head and whose every changed path is of class.
func traceEnv(t *testing.T, head, class string, deadline time.Duration) run.Env {
	return run.Env{HeadRoot: head, Temp: t.TempDir(), Classes: classesAs(class), Deadline: deadline}
}

// traceRecord is one record of the trace: its kind and its fields, a quoted value unquoted.
type traceRecord struct {
	kind   string
	fields map[string]string
}

func (r traceRecord) String() string {
	var b strings.Builder
	b.WriteString(r.kind)
	for _, k := range slices.Sorted(maps.Keys(r.fields)) {
		fmt.Fprintf(&b, " %s=%s", k, r.fields[k])
	}
	return b.String()
}

var (
	traceLine  = regexp.MustCompile(`quality: trace (stage-start|stage-end|command-start|command-end|command-unfinished)( .*)?$`)
	traceField = regexp.MustCompile(`^ ([a-z_]+)=("(?:[^"\\]|\\.)*"|-?[0-9]+|[a-z-]+)`)
	traceLabel = regexp.MustCompile(`^[a-z-]+$`)
	traceInt   = regexp.MustCompile(`^-?[0-9]+$`)
)

// traceKeys is the class of each field a record may hold: a count or a time in milliseconds, a
// boolean, a fixed label, or a repository path.
var traceKeys = map[string]string{
	"op": "int", "deadline_ms": "int", "report_left_ms": "int", "elapsed_ms": "int", "running_ms": "int", "exit": "int", "signal": "int",
	"failed": "bool", "abandoned": "bool", "started": "bool", "finished": "bool",
	"tool": "label", "stage": "label", "step": "label", "tree": "label", "ctx_command": "label", "ctx_stage": "label", "ctx_report": "label",
	"program": "path", "module": "path",
}

// traceRecords is every record of the trace in log. A trace line that is not a record of the
// bounded fields, with each field once and of its class, fails the test.
func traceRecords(t *testing.T, text string) []traceRecord {
	t.Helper()
	var records []traceRecord
	for _, line := range strings.Split(text, "\n") {
		if !strings.Contains(line, "quality: trace ") {
			continue
		}
		m := traceLine.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("the trace line %q is no record", line)
		}
		r := traceRecord{kind: m[1], fields: map[string]string{}}
		for rest := m[2]; rest != ""; {
			f := traceField.FindStringSubmatch(rest)
			if f == nil {
				t.Fatalf("the record %q holds a field of no known form at %q", line, rest)
			}
			rest = rest[len(f[0]):]
			key, value := f[1], f[2]
			if _, dup := r.fields[key]; dup {
				t.Fatalf("the record %q holds %s twice", line, key)
			}
			switch traceKeys[key] {
			case "int":
				if !traceInt.MatchString(value) {
					t.Fatalf("the record %q holds %s=%s, not a number", line, key, value)
				}
			case "bool":
				if value != "true" && value != "false" {
					t.Fatalf("the record %q holds %s=%s, not a boolean", line, key, value)
				}
			case "label":
				if !traceLabel.MatchString(value) {
					t.Fatalf("the record %q holds %s=%s, not a label", line, key, value)
				}
			case "path":
				unquoted, err := strconv.Unquote(value)
				if err != nil || !filepath.IsLocal(unquoted) {
					t.Fatalf("the record %q holds %s=%s, not a quoted repository path", line, key, value)
				}
				value = unquoted
			default:
				t.Fatalf("the record %q holds the field %s, which no record has", line, key)
			}
			r.fields[key] = value
		}
		records = append(records, r)
	}
	return records
}

// oneTraceRecord is the one record of kind whose fields hold each of want.
func oneTraceRecord(t *testing.T, records []traceRecord, kind string, want map[string]string) traceRecord {
	t.Helper()
	var found []traceRecord
	for _, r := range records {
		if r.kind != kind {
			continue
		}
		matches := true
		for k, v := range want {
			if r.fields[k] != v {
				matches = false
			}
		}
		if matches {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d %s records hold %v, want 1; the trace:\n%v", len(found), kind, want, records)
	}
	return found[0]
}

// requireTraceFields fails the test for each field of want that r does not hold with its value.
func requireTraceFields(t *testing.T, r traceRecord, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if got, ok := r.fields[k]; !ok || got != v {
			t.Errorf("the record %v holds %s=%q, want %q", r, k, got, v)
		}
	}
}

// lockedLog is a log's output that a command can write to while the test reads it.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// captureLog sends the standard logger, which the trace writes to, into a buffer until the test
// ends.
func captureLog(t *testing.T) *lockedLog {
	t.Helper()
	l := &lockedLog{}
	saved := log.Writer()
	log.SetOutput(l)
	t.Cleanup(func() { log.SetOutput(saved) })
	return l
}

// A command's records name its work as its producer gives it, hold only the bounded fields, and
// hold nothing of what the command was given or printed: its arguments, environment and output
// all hold a marker, its directory is a temporary one named by the marker, and the failure its
// tool returns quotes the output, and no record holds the marker.
func TestCommandRecordsNameTheWorkAndHoldNoArgumentEnvironmentOutputOrDirectory(t *testing.T) {
	const marker = "quality-trace-marker-a41f"
	logged := captureLog(t)
	head := filepath.Join(t.TempDir(), marker)
	if err := os.Mkdir(head, 0o755); err != nil {
		t.Fatal(err)
	}
	tool := traceTool{name: census.Tsc, work: func(ctx context.Context, side run.Side) error {
		ctx = run.WithWork(ctx, run.Work{Step: "check", Program: "packages/app/tsconfig.json"})
		out, err := command(ctx, side.Root, []string{"QUALITY_TRACE_MARKER=" + marker}, "sh", "-c", `echo "$1 $QUALITY_TRACE_MARKER"; echo "$1" >&2; exit 3`, "sh", marker)
		if err != nil {
			return err
		}
		return &run.Unreadable{Reason: fmt.Sprintf("tsc exited %d: %s%s", out.Exit, out.Stdout, out.Stderr)}
	}}
	row := run.Execute(context.Background(), tool, traceEnv(t, head, "typescript", time.Minute), []gitx.Change{{Status: 'A', Path: "packages/app/src/a.ts"}})
	if row.Status != run.StatusFailed || !strings.Contains(row.Reason, marker) {
		t.Fatalf("row %s %q, want FAILED with the command's output, which holds the marker", row.Status, row.Reason)
	}
	text := logged.String()
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "quality: trace ") && strings.Contains(line, marker) {
			t.Errorf("the trace record %q holds the marker", line)
		}
	}
	records := traceRecords(t, text)
	work := map[string]string{"tool": "tsc", "stage": "head", "step": "check", "tree": "head", "program": "packages/app/tsconfig.json"}
	start := oneTraceRecord(t, records, "command-start", work)
	if len(start.fields) != len(work)+1 {
		t.Errorf("command-start %v holds fields other than its op and its work", start)
	}
	end := oneTraceRecord(t, records, "command-end", work)
	requireTraceFields(t, end, map[string]string{
		"op": start.fields["op"], "started": "true", "exit": "3", "signal": "0", "finished": "true",
		"ctx_command": "open", "ctx_stage": "open", "ctx_report": "open",
	})
	requireTraceFields(t, oneTraceRecord(t, records, "stage-end", map[string]string{"stage": "head"}), map[string]string{"tool": "tsc", "failed": "true", "abandoned": "false"})
}

// A command started, as tsc's last clean is, under a context its stage's deadline does not end:
// its record says its own context was open while the stage's had passed its deadline and the
// report's was open.
func TestCommandRecordStatesEachContextApart(t *testing.T) {
	logged := captureLog(t)
	tool := traceTool{name: census.Tsc, work: func(ctx context.Context, side run.Side) error {
		<-ctx.Done()
		if _, err := command(run.WithWork(context.WithoutCancel(ctx), run.Work{Step: "clean"}), side.Root, nil, "true"); err != nil {
			return err
		}
		return ctx.Err()
	}}
	row := run.Execute(context.Background(), tool, traceEnv(t, t.TempDir(), "typescript", 50*time.Millisecond), []gitx.Change{{Status: 'A', Path: "packages/app/src/a.ts"}})
	if row.Status != run.StatusFailed {
		t.Fatalf("row %s %q, want FAILED past the side's deadline", row.Status, row.Reason)
	}
	records := traceRecords(t, logged.String())
	requireTraceFields(t, oneTraceRecord(t, records, "command-end", map[string]string{"step": "clean"}), map[string]string{
		"finished": "true", "exit": "0", "ctx_command": "open", "ctx_stage": "deadline", "ctx_report": "open",
	})
	requireTraceFields(t, oneTraceRecord(t, records, "stage-end", map[string]string{"stage": "head"}), map[string]string{
		"failed": "true", "ctx_stage": "deadline", "ctx_report": "open",
	})
}

// traceDemoCopy, set in the copy of this test binary that
// TestTraceInTheLogNamesTheInterruptedProgramAndModule starts, makes that test run the stages
// whose log the test reads.
const traceDemoCopy = "QUALITY_TEST_TRACE_COPY"

// The report's trace on its standard output and error, read as .github/scripts/harness-pool.sh
// keeps the pooled report's log (`> <entry>.log 2>&1`), names each real child a deadline
// interrupted as unfinished, by the TypeScript program or Go module it ran for, and the context
// whose deadline ended it: a tsc stage whose own one-second deadline passes while the slow one of
// its two concurrent programs runs, and a golangci-lint stage that a report's one-second deadline
// ends while the slow one of its modules runs.
func TestTraceInTheLogNamesTheInterruptedProgramAndModule(t *testing.T) {
	if os.Getenv(traceDemoCopy) == "1" {
		traceDemo(t)
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "quality-report.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestTraceInTheLogNamesTheInterruptedProgramAndModule$", "-test.count=1")
	cmd.Env = append(os.Environ(), traceDemoCopy+"=1")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	runErr := cmd.Run()
	if err := logFile.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if runErr != nil {
		t.Fatalf("the copy that ran the stages failed: %v; its log:\n%s", runErr, data)
	}
	if strings.Contains(string(data), "cause-marker-93be") {
		t.Errorf("the log holds the report context's cause; the log:\n%s", data)
	}
	records := traceRecords(t, string(data))
	killed := strconv.Itoa(int(syscall.SIGKILL))

	tsc := map[string]string{"tool": "tsc", "stage": "head", "step": "check", "tree": "head"}
	requireTraceFields(t, oneTraceRecord(t, records, "stage-start", map[string]string{"tool": "tsc", "stage": "head"}), map[string]string{"deadline_ms": "1000"})
	slow := oneTraceRecord(t, records, "command-start", withField(tsc, "program", "packages/slow/tsconfig.json"))
	requireTraceFields(t, oneTraceRecord(t, records, "command-end", map[string]string{"op": slow.fields["op"]}), withFields(tsc, map[string]string{
		"program": "packages/slow/tsconfig.json", "started": "true", "exit": "-1", "signal": killed, "finished": "false",
		"ctx_command": "deadline", "ctx_stage": "deadline", "ctx_report": "open",
	}))
	requireTraceFields(t, oneTraceRecord(t, records, "command-end", withField(tsc, "program", "packages/quick/tsconfig.json")), map[string]string{
		"exit": "0", "signal": "0", "finished": "true", "ctx_command": "open",
	})
	requireTraceFields(t, oneTraceRecord(t, records, "stage-end", map[string]string{"tool": "tsc", "stage": "head"}), map[string]string{
		"failed": "true", "abandoned": "false", "ctx_stage": "deadline", "ctx_report": "open",
	})

	golangci := map[string]string{"tool": "golangci-lint", "stage": "head", "step": "lint", "tree": "head"}
	start := oneTraceRecord(t, records, "stage-start", map[string]string{"tool": "golangci-lint", "stage": "head"})
	requireTraceFields(t, start, map[string]string{"deadline_ms": "60000"})
	if left, err := strconv.Atoi(start.fields["report_left_ms"]); err != nil || left > 1000 {
		t.Errorf("stage-start %v does not give the report's time left, at most its one second", start)
	}
	slow = oneTraceRecord(t, records, "command-start", withField(golangci, "module", "packages/slow"))
	requireTraceFields(t, oneTraceRecord(t, records, "command-end", map[string]string{"op": slow.fields["op"]}), withFields(golangci, map[string]string{
		"module": "packages/slow", "started": "true", "signal": killed, "finished": "false",
		"ctx_command": "deadline", "ctx_stage": "deadline", "ctx_report": "deadline",
	}))
	requireTraceFields(t, oneTraceRecord(t, records, "command-end", withField(golangci, "module", "packages/quick")), map[string]string{"finished": "true"})
	requireTraceFields(t, oneTraceRecord(t, records, "stage-end", map[string]string{"tool": "golangci-lint", "stage": "head"}), map[string]string{
		"failed": "true", "ctx_stage": "deadline", "ctx_report": "deadline",
	})
}

// traceWork is one program's or module's command in traceDemo: true, which ends at once, or a
// sleep that a deadline interrupts.
type traceWork struct {
	name string
	argv []string
}

// traceDemo runs the two stages TestTraceInTheLogNamesTheInterruptedProgramAndModule reads the
// trace of, in the copy it starts.
func traceDemo(t *testing.T) {
	head := t.TempDir()
	programs := []traceWork{{"packages/quick/tsconfig.json", []string{"true"}}, {"packages/slow/tsconfig.json", []string{"sleep", "30"}}}
	tsc := traceTool{name: census.Tsc, work: func(ctx context.Context, side run.Side) error {
		return tscEach(programs, func(_ int, p traceWork) error {
			_, err := command(run.WithWork(ctx, run.Work{Step: "check", Program: p.name}), side.Root, nil, p.argv[0], p.argv[1:]...)
			return err
		})
	}}
	row := run.Execute(context.Background(), tsc, traceEnv(t, head, "typescript", time.Second), []gitx.Change{{Status: 'A', Path: "packages/slow/src/a.ts"}})
	if row.Status != run.StatusFailed || row.Reason != "head: did not end within 1s" {
		t.Errorf("tsc's row %s %q, want FAILED past the side's deadline", row.Status, row.Reason)
	}

	modules := []traceWork{{"packages/quick", []string{"true"}}, {"packages/slow", []string{"sleep", "30"}}}
	golangci := traceTool{name: census.Golangci, work: func(ctx context.Context, side run.Side) error {
		for _, m := range modules {
			if _, err := command(run.WithWork(ctx, run.Work{Step: "lint", Module: m.name}), side.Root, nil, m.argv[0], m.argv[1:]...); err != nil {
				return err
			}
		}
		return nil
	}}
	const cause = "the report's 1s deadline passed, cause-marker-93be"
	ctx, cancel := context.WithTimeoutCause(context.Background(), time.Second, errors.New(cause))
	defer cancel()
	row = run.Execute(ctx, golangci, traceEnv(t, head, "go", time.Minute), []gitx.Change{{Status: 'A', Path: "packages/slow/a.go"}})
	if row.Status != run.StatusFailed || row.Reason != "head: "+cause {
		t.Errorf("golangci-lint's row %s %q, want FAILED with the report's cause", row.Status, row.Reason)
	}
}

func withField(fields map[string]string, key, value string) map[string]string {
	return withFields(fields, map[string]string{key: value})
}

// withFields is fields with more added.
func withFields(fields, more map[string]string) map[string]string {
	out := maps.Clone(fields)
	maps.Copy(out, more)
	return out
}
