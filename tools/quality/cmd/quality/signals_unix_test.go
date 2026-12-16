//go:build unix

package main

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
)

func TestSignalContextHelper(t *testing.T) {
	mode := os.Getenv("QUALITY_TEST_SIGNAL_CONTEXT")
	if mode == "" {
		return
	}
	if ignored := signal.Ignored(syscall.SIGHUP); ignored != (mode == "ignored") {
		t.Fatalf("inherited ignored SIGHUP = %v, mode %s", ignored, mode)
	}
	ctx, stop := signalContext()
	defer stop()
	if mode == "ignored" && !signal.Ignored(syscall.SIGHUP) {
		t.Fatal("signalContext subscribed to an inherited ignored SIGHUP")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	if mode == "ignored" {
		// Ignored hangup remains ignored; SIGTERM must still cancel the root context.
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("signal did not cancel the root context")
	}
}

func signalContextChild(t *testing.T, ignored bool) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	args := []string{"-test.run=^TestSignalContextHelper$", "-test.v"}
	mode := "hangup"
	cmd := exec.CommandContext(ctx, exe, args...)
	if ignored {
		mode = "ignored"
		cmd = exec.CommandContext(ctx, "sh", append([]string{"-c", "trap '' HUP; exec \"$@\"", "sh", exe}, args...)...)
	}
	cmd.Dir = t.TempDir()
	cmd.Env = testexec.SelfEnv(os.Environ(), "QUALITY_TEST_SIGNAL_CONTEXT="+mode)
	cmd.WaitDelay = time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("signal context child (%s): %v\n%s", mode, err, out)
	}
}

func TestSignalContextCancelsOnHangup(t *testing.T) {
	signalContextChild(t, false)
}

func TestSignalContextPreservesIgnoredHangup(t *testing.T) {
	signalContextChild(t, true)
}
