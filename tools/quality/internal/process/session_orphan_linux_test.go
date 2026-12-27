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
// cancellation must stop it without reading an unrelated process. An unrelated stat FIFO stays
// open until the test returns, so a cleanup that walks the entire proc root would block on it.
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
	// The proc root shows this process, the session's members, and an unrelated entry that
	// sorts first. Its stat FIFO cannot reach EOF while this test holds it open.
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
	defer stat.Close()

	cancel()
	select {
	case err := <-ran:
		ran <- err // for the row's cleanup, which waits for the command's return
		// Run returns the context's error alone only when its cleanup succeeded (process.go).
		// Errorf, not Fatalf, so a failing cleanup still shows the member it left below.
		if err != context.Canceled { //nolint:errorlint // a joined cleanup error must fail here
			t.Errorf("command returned %v, want context.Canceled alone", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("command did not return while the unrelated stat FIFO was held open")
	}
	processtest.WaitExited(t, child)
	processtest.WaitExited(t, parent)
	processtest.WaitReaped(t, child)
}
