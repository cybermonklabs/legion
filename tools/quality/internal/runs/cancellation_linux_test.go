//go:build linux

package runs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/tools/quality/internal/process"
	"github.com/sjawhar/legion/tools/quality/internal/processtest"
)

func TestRunsCancellationHelper(t *testing.T) {
	processtest.Helper(t)
}

func TestCallCancellationPreservesItsCauseAndStopsItsSession(t *testing.T) {
	t.Setenv("QUALITY_FAKE_GH", "")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	for _, row := range []struct {
		name, prefix string
	}{
		{"no-status", ""},
		{"success-status", "HTTP/1.1 200 OK\r\n\r\n{\"partial\":"},
		{"refusal-status", "HTTP/1.1 503 Service Unavailable\r\n\r\n{\"partial\":"},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture := processtest.New(t)
			args := append([]string{exe}, fixture.Args("TestRunsCancellationHelper", "group")...)
			for i := range args {
				args[i] = quote(args[i])
			}
			// The response prefix is written before either helper announces readiness.
			// exec retains the command's session while the helper creates another group. call
			// starts the script with the test's own environment, so it drops Bazel's test-runner
			// variables before it starts the test binary (testexec.SelfUnset).
			gh := filepath.Join(t.TempDir(), "gh")
			script := fmt.Sprintf("#!/bin/sh\n%sprintf '%%s' %s\nexec %s\n", testexec.SelfUnset(), quote(row.prefix), strings.Join(args, " "))
			if err := os.WriteFile(gh, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			var headers map[string]string
			var body []byte
			var callErr error
			go func() {
				headers, body, callErr = call(ctx, gh, "repos/acme/repo/actions/artifacts")
				close(done)
			}()
			t.Cleanup(func() {
				cancel()
				fixture.Close()
				select {
				case <-done:
				case <-time.After(10 * time.Second):
					t.Error("artifact read did not return after owned-process cleanup")
				}
			})
			parent, child := fixture.Wait(t)
			if parent.Session != parent.PID || child.Session != parent.Session || child.Group == parent.Group || child.Group != child.PID {
				t.Fatalf("want an isolated session and a child in another group; parent %+v, child %+v", parent, child)
			}
			cancel()
			select {
			case <-done:
			case <-time.After(process.CleanupWait + process.PipeWait + 2*time.Second):
				t.Fatal("artifact read exceeded the cancellation cleanup bound")
			}
			processtest.WaitExited(t, parent)
			processtest.WaitExited(t, child)
			if !errors.Is(callErr, context.Canceled) {
				t.Errorf("call error = %v; want preserved context.Canceled after %s output", callErr, row.name)
			}
			if headers != nil || body != nil {
				t.Errorf("cancelled call returned headers %v and body %q; want no partial response", headers, body)
			}
		})
	}
}
