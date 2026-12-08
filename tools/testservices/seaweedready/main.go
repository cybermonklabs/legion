// Command seaweedready is the health check of //bazel/seaweedfs:server. It preserves
// rules_itest 0.0.61's GET / check and records the process's first successful readiness.
package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/testservicetiming"
)

func main() {
	if err := check(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "seaweedready:", err)
		os.Exit(1)
	}
}

func check(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: seaweedready <S3 port>")
	}
	// Match runner/service_instance.go:113-155 in rules_itest 0.0.61: the default
	// transport and redirect policy, a 50 ms timeout, GET, and HTTP 200 or 204.
	// Close rather than read the response body; a close error is logged, not a refusal.
	client := http.Client{Timeout: 50 * time.Millisecond}
	response, err := client.Get("http://127.0.0.1:" + args[0] + "/")
	if err != nil {
		return err
	}
	ready := time.Now()
	if err := response.Body.Close(); err != nil {
		fmt.Fprintln(os.Stderr, "error closing http body:", err)
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("GET / returned %s, want 200 or 204", response.Status)
	}
	outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if outputs == "" {
		return nil
	}
	tmp := os.Getenv("TEST_TMPDIR")
	if tmp == "" {
		return fmt.Errorf("TEST_TMPDIR is unset, so the server's timing handoff cannot be read")
	}
	cluster := filepath.Join(tmp, "seaweedfs")
	// Serialize passing rechecks: none may return success before the first has appended.
	// The starter keeps this lock file across restarts, and clears only the result markers.
	lock, err := os.OpenFile(cluster+".timing-lock", os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	if text, err := os.ReadFile(cluster + ".timing-error"); err == nil {
		return fmt.Errorf("an earlier check could not record this start: %s", text)
	} else if !os.IsNotExist(err) {
		return err
	}
	// A measurement failure is permanent for this start. Retrying health checks must not
	// hide an append error or emit a second pair after a result marker could not be written.
	failed := func(err error) error {
		if markErr := os.WriteFile(cluster+".timing-error", []byte(err.Error()), 0o600); markErr != nil {
			return fmt.Errorf("%w; record that timing failure: %v", err, markErr)
		}
		return err
	}
	if _, err := os.Stat(cluster + ".timed"); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return failed(err)
	}
	handoff, err := os.Open(cluster + ".started")
	if err != nil {
		return failed(err)
	}
	var pid int
	var began, started int64
	_, err = fmt.Fscan(handoff, &pid, &began, &started)
	_ = handoff.Close()
	if err != nil {
		return failed(fmt.Errorf("read the server's pid and preparation/exec boundaries: %w", err))
	}
	if err := testservicetiming.Process("seaweedfs", pid, time.UnixMicro(began), time.UnixMicro(started), ready); err != nil {
		return failed(err)
	}
	if err := os.WriteFile(cluster+".timed", nil, 0o600); err != nil {
		return failed(err)
	}
	return nil
}
