//go:build linux

package tools

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/tools/quality/internal/process"
	"github.com/sjawhar/legion/tools/quality/internal/processtest"
)

func TestCommandSessionHelper(t *testing.T) {
	processtest.Helper(t)
}

type sessionCommand struct {
	cancel        context.CancelFunc
	done          chan struct{}
	err           error
	parent, child processtest.Member
}

func startSessionCommand(t *testing.T) *sessionCommand {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fixture := processtest.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	c := &sessionCommand{cancel: cancel, done: make(chan struct{})}
	dir := t.TempDir()
	// command adds to the test's own environment, so a shell that drops Bazel's test-runner
	// variables execs the test binary in its place (testexec.SelfUnset).
	go func() {
		args := append([]string{"-c", testexec.SelfUnset() + `exec "$0" "$@"`, exe}, fixture.Args("TestCommandSessionHelper", "group")...)
		_, c.err = command(ctx, dir, nil, "/bin/sh", args...)
		close(c.done)
	}()
	t.Cleanup(func() {
		cancel()
		fixture.Close() // Also releases a leaked descendant's descriptors on a failing implementation.
		select {
		case <-c.done:
		case <-time.After(10 * time.Second):
			t.Error("adapter did not return after exact owned-process cleanup")
		}
	})
	c.parent, c.child = fixture.Wait(t)
	return c
}

func awaitSessionCommand(t *testing.T, c *sessionCommand) {
	t.Helper()
	select {
	case <-c.done:
		if !errors.Is(c.err, context.Canceled) {
			t.Fatalf("command returned %v, want context.Canceled", c.err)
		}
	case <-time.After(process.CleanupWait + process.PipeWait + 2*time.Second):
		t.Fatal("command did not return within the cancellation cleanup bound")
	}
}

func TestCommandCancellationStopsItsSessionAcrossProcessGroups(t *testing.T) {
	target := startSessionCommand(t)
	sibling := startSessionCommand(t)
	if target.parent.Session != target.parent.PID || target.child.Session != target.parent.Session || target.child.Group != target.child.PID || target.child.Group == target.parent.Group {
		t.Fatalf("want an own-session command and a same-session descendant in another group; parent %+v, child %+v", target.parent, target.child)
	}
	if sibling.parent.Session == target.parent.Session || sibling.child.Session != sibling.parent.Session {
		t.Fatalf("sibling adapter did not get a separate session: target %+v, sibling %+v", target.parent, sibling.parent)
	}
	target.cancel()
	awaitSessionCommand(t, target)
	processtest.WaitExited(t, target.parent)
	// The descendant outlives its parent with process-group-only cancellation. Keep its readiness
	// connection open here, so test teardown cannot make that implementation appear to work.
	processtest.WaitExited(t, target.child)
	if !processtest.Alive(t, sibling.parent) || !processtest.Alive(t, sibling.child) {
		t.Fatal("cancelling one adapter stopped another adapter's session")
	}
	select {
	case <-sibling.done:
		t.Fatalf("sibling adapter returned before its cancellation: %v", sibling.err)
	default:
	}
	sibling.cancel()
	awaitSessionCommand(t, sibling)
	processtest.WaitExited(t, sibling.parent)
	processtest.WaitExited(t, sibling.child)
}
