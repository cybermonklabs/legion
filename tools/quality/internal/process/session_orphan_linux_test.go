//go:build linux

package process_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/process"
	"github.com/sjawhar/legion/tools/quality/internal/processtest"
)

func TestSessionHelper(t *testing.T) {
	processtest.Helper(t)
}

// TestCancellationStopsAReparentedMemberWhateverTheProcessCount: a command's descendant that
// double-forked into another process group keeps the session after its parent exits, and its
// cancellation must stop it however many processes the machine runs. The cleanup reads a proc
// root whose first entry takes longer than CleanupWait to read, as a /proc of tens of thousands
// of processes does on a loaded machine; a cleanup that finds members by reading every entry
// ends before it reaches the descendant.
func TestCancellationStopsAReparentedMemberWhateverTheProcessCount(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fixture := processtest.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := process.CommandContext(ctx, exe, fixture.Args("TestSessionHelper", "orphan")...)
	cmd.Dir = t.TempDir()
	proc := t.TempDir()
	process.StopSessionAtForTest(cmd, proc)
	ran := make(chan error, 1)
	go func() { ran <- cmd.Run() }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-ran:
		case <-time.After(process.CleanupWait + process.PipeWait + 10*time.Second):
			t.Error("command did not return after its cancellation")
		}
	})
	parent, child := fixture.Wait(t)
	if child.Session != parent.Session || child.Group == parent.Group {
		t.Fatalf("want a same-session descendant in another group; parent %+v, child %+v", parent, child)
	}
	processtest.WaitReparented(t, child, parent)
	// The proc root shows this process, the session's members and one slow entry, which sorts
	// first: its stat answers only once CleanupWait has passed.
	for _, pid := range []int{os.Getpid(), parent.PID, child.PID} {
		if err := os.Symlink(filepath.Join("/proc", strconv.Itoa(pid)), filepath.Join(proc, strconv.Itoa(pid))); err != nil {
			t.Fatal(err)
		}
	}
	slow := filepath.Join(proc, "1")
	if err := os.Mkdir(slow, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(slow, "stat"), 0o600); err != nil {
		t.Fatal(err)
	}
	stat, err := os.OpenFile(filepath.Join(slow, "stat"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stat.WriteString("1 (init) S 0 1 1 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 1\n"); err != nil {
		t.Fatal(err)
	}
	released := time.AfterFunc(process.CleanupWait+500*time.Millisecond, func() { _ = stat.Close() })
	defer released.Stop()
	defer stat.Close()

	cancelled := time.Now()
	cancel()
	select {
	case err := <-ran:
		ran <- err // for the row's cleanup, which waits for the command's return
		took := time.Since(cancelled)
		// Run returns the context's error alone only when its cleanup succeeded (process.go).
		// Errorf, not Fatalf, so a failing cleanup still shows the member it left below.
		if err != context.Canceled { //nolint:errorlint // a joined cleanup error must fail here
			t.Errorf("command returned %v, want context.Canceled alone", err)
		}
		// The cleanup reads only this process's own descendants, so a slow entry elsewhere in
		// the proc root costs it nothing; a cleanup that read every entry would end at the bound.
		if took >= process.CleanupWait {
			t.Errorf("command returned %v after its cancellation, at or past the %v cleanup bound", took, process.CleanupWait)
		}
	case <-time.After(process.CleanupWait + process.PipeWait + 5*time.Second):
		t.Fatal("command did not return within its cancellation cleanup bound")
	}
	processtest.WaitExited(t, child)
	processtest.WaitExited(t, parent)
	processtest.WaitReaped(t, child)
}
