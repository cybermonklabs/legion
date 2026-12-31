package processhub

import (
	"fmt"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// StandStill stops member i's process with SIGSTOP, as a server that hangs, and returns once the
// kernel has stopped it: its connections stay open and it answers nothing. goOn lets it run again.
// A member that still stands still at the test's end is killed with the others.
func (h *Hub) StandStill(t testing.TB, i int) (goOn func()) {
	t.Helper()
	pid := h.Members[i].Cmd.Process.Pid
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatalf("stop member n%d: %v", i+1, err)
	}
	stopped := make(chan error, 1)
	go func() {
		var status syscall.WaitStatus
		_, err := syscall.Wait4(pid, &status, syscall.WUNTRACED, nil)
		if err == nil && !status.Stopped() {
			err = fmt.Errorf("it ended with status %d", status)
		}
		stopped <- err
	}()
	if err := testwait.Receive(t, fmt.Sprintf("member n%d to stand still", i+1), stopped); err != nil {
		t.Fatalf("stop member n%d: %v", i+1, err)
	}
	return func() {
		t.Helper()
		if err := syscall.Kill(pid, syscall.SIGCONT); err != nil {
			t.Fatalf("let member n%d go on: %v", i+1, err)
		}
	}
}
