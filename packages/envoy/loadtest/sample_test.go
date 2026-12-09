package main

import (
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestProcAliveSeesAZombieAndAReapedProcessAsGone(t *testing.T) {
	if !procAlive(os.Getpid()) {
		t.Fatal("this test's own process reads as gone")
	}
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	// Until Wait reaps it, the exited child stays in /proc as a zombie.
	testwait.Until(t, fmt.Sprintf("the exited, unreaped child %d to read as gone", pid), func() (bool, bool) {
		alive := procAlive(pid)
		return alive, !alive
	})
	_ = cmd.Wait()
	if procAlive(pid) {
		t.Fatalf("reaped child %d reads as alive", pid)
	}
}
