//go:build linux

package process_test

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/process"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

type cleanupTool struct {
	proc, dir string
	ready     chan struct{}
	// ran receives the error the command's Run returned, which the row's reason goes on with.
	ran chan error
}

func (cleanupTool) Name() string       { return "shellcheck" }
func (cleanupTool) Triggers() []string { return nil }
func (cleanupTool) Configs() []string  { return nil }
func (cleanupTool) Plan(context.Context, run.Env, []string, []string, bool) (run.Plan, error) {
	return run.Plan{Pin: "test"}, nil
}
func (tool cleanupTool) Run(ctx context.Context, _ run.Env, _ run.Side, _ run.Plan) (run.Result, error) {
	cmd := process.CommandContext(ctx, "sh", "-c", "echo ready; exec sleep 60")
	cmd.Dir = tool.dir
	cmd.Stdout = &readiness{ready: tool.ready}
	process.FailSessionScanForTest(cmd, tool.proc)
	err := cmd.Run()
	tool.ran <- err
	return run.Result{}, err
}

type readiness struct {
	ready chan struct{}
	once  sync.Once
}

func (w *readiness) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.ready) })
	return len(p), nil
}

func TestReportKeepsCancellationCauseAndLogsIncompleteSessionCleanup(t *testing.T) {
	proc := t.TempDir()
	// A real malformed-membership read, not an injected cleanup error: cleanup must keep
	// rescanning until its bound and report that it could not observe an empty session. The
	// cleanup walks this process's descendants, so the malformed entry is listed as its child.
	self := strconv.Itoa(os.Getpid())
	if err := os.MkdirAll(filepath.Join(proc, self, "task", self), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, self, "task", self, "children"), []byte("11 "), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(proc, "11"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, "11", "stat"), []byte("11 no comm\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	dir := t.TempDir()
	tool := cleanupTool{proc: proc, dir: dir, ready: make(chan struct{}), ran: make(chan error, 1)}
	env := run.Env{
		HeadRoot: dir, Temp: t.TempDir(), Deadline: time.Minute,
		Classes: func(_ string, paths []string) (map[string]string, error) {
			classes := make(map[string]string, len(paths))
			for _, path := range paths {
				classes[path] = "shell"
			}
			return classes, nil
		},
	}
	done := make(chan run.Row, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- run.Execute(ctx, tool, env, []gitx.Change{{Status: 'A', Path: "a.sh"}})
	}()
	t.Cleanup(func() {
		cancel(nil)
		select {
		case <-finished:
		case <-time.After(10 * time.Second):
			t.Error("report command did not finish owned-session cleanup")
		}
	})
	select {
	case <-tool.ready:
	case <-time.After(10 * time.Second):
		t.Fatal("the report did not start its command")
	}
	cause := errors.New("the report's deadline passed")
	cancel(cause)
	select {
	case row := <-done:
		// The row keeps the report's own cause first and goes on with the error Run returned:
		// the context's error joined with the incomplete session cleanup, which says more.
		var ran error
		select {
		case ran = <-tool.ran:
		default:
			t.Fatal("the tool's Run had not returned when the report's row did")
		}
		if !errors.Is(ran, context.Canceled) || !strings.Contains(ran.Error(), "session cleanup incomplete") {
			t.Fatalf("Run returned %v, want the context's error joined with the incomplete cleanup", ran)
		}
		if row.Status != run.StatusFailed || row.Reason != "head: "+cause.Error()+": "+ran.Error() {
			t.Fatalf("row = %+v, want FAILED with the original report cause and Run's error", row)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("report did not return after bounded incomplete cleanup")
	}
	for _, want := range []string{"quality: command ", "session cleanup incomplete", "not observed empty", "11/stat"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("cleanup log %q lacks %q", logs.String(), want)
		}
	}
}
