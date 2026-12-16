//go:build linux

package gitx

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/tools/quality/internal/process"
	"github.com/sjawhar/legion/tools/quality/internal/processtest"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

func TestRunSessionHelper(t *testing.T) {
	processtest.Helper(t)
}

func TestRunCancellationBoundsEscapedSessionOutput(t *testing.T) {
	repo := testgit.Init(t, map[string]string{"a.sh": "echo\n"})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fixture := processtest.New(t)
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	// git runs the alias with the test's own environment, so the alias drops Bazel's test-runner
	// variables before it starts the test binary (testexec.SelfUnset).
	alias := "!" + strings.TrimSuffix(testexec.SelfUnset(), "\n") + "; exec " + quote(exe)
	for _, arg := range fixture.Args("TestRunSessionHelper", "session") {
		alias += " " + quote(arg)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var runErr error
	var out []byte
	go func() {
		out, runErr = Run(ctx, repo, nil, "-c", "alias.quality-cancel="+alias, "quality-cancel")
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		fixture.Close() // A broken pipe-wait implementation must not hang the rest of the suite.
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("git did not return after exact owned-process cleanup")
		}
	})
	parent, escaped := fixture.Wait(t)
	if escaped.Session != escaped.PID || escaped.Session == parent.Session {
		t.Fatalf("descendant did not escape the command's session: parent %+v, descendant %+v", parent, escaped)
	}
	cancel()
	select {
	case <-done:
		if !errors.Is(runErr, context.Canceled) || out != nil {
			t.Fatalf("Run = %q, %v; want no output and context.Canceled", out, runErr)
		}
	case <-time.After(process.CleanupWait + process.PipeWait + 2*time.Second):
		t.Fatal("git's pipe-copy wait exceeded the cancellation cleanup bound")
	}
	processtest.WaitExited(t, parent)
	// The escaped child still owns stdout. Returning above must not depend on killing it, nor
	// may a pipe cutoff turn the cancelled Git read into successful, incomplete output.
	if !processtest.Alive(t, escaped) {
		t.Fatal("cancellation reached the escaped session instead of bounding the pipe-copy wait")
	}
}
