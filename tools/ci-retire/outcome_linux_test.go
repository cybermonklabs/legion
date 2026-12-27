//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func outcomeState(t *testing.T, f *fixture) lifetime {
	t.Helper()
	for _, name := range []string{"GOROOT", "GOCACHE", "GOMODCACHE", "GOPATH", "LEGION_BASE_SNAPSHOTS", "BEP_DIR", "GITHUB_ENV"} {
		t.Setenv(name, "")
	}
	t.Setenv("GITHUB_WORKSPACE", f.repository)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("LEGION_RETIRE_SESSION", "1")
	return lifetime{
		Kind:       "inventory",
		Repository: f.repository,
		Scratch:    f.scratch,
		Workspace:  f.workspace,
		Head:       f.head,
		Bazel:      f.raw,
		Protected:  paths{f.protected, f.selected, f.complete},
		Phase:      "unused",
	}
}

func saveOutcomeState(t *testing.T, state *lifetime) (string, identity) {
	t.Helper()
	path := filepath.Join(state.Scratch, ".ci-retire-state")
	file, err := openState(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := saveState(file, state); err != nil {
		t.Fatal(err)
	}
	id, err := recordIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, id
}

func finishBeforeStopSignal(t *testing.T, state *lifetime, statePath string, stateID identity, complete, stop func() error) (int, string) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	diagnostics, err := os.CreateTemp(t.TempDir(), "diagnostics")
	if err != nil {
		t.Fatal(err)
	}
	previousStderr := os.Stderr
	os.Stderr = diagnostics
	defer func() {
		os.Stderr = previousStderr
		diagnostics.Close()
	}()
	var outcome lifetimeResult
	finishCancellation := sync.OnceValue(beginCancellation(&outcome))
	defer finishCancellation()
	held := make(chan struct{})
	release := make(chan struct{})
	releaseStop := sync.OnceFunc(func() { close(release) })
	done := make(chan struct{})
	var local int
	go func() {
		local = state.finishLifetime(statePath, stateID, complete, func() error {
			close(held)
			<-release
			return stop()
		}, &outcome)
		close(done)
	}()
	defer func() {
		releaseStop()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("lifetime finalization did not stop after release")
		}
	}()
	select {
	case <-held:
	case <-done:
		t.Fatalf("lifetime finalization skipped server stop: %d", local)
	case <-deadline.C:
		t.Fatal("lifetime finalization did not reach server stop")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for cancellationStatus() != 143 {
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatal("SIGTERM was not available for forwarding while server stop was held")
		}
	}
	releaseStop()
	select {
	case <-done:
	case <-deadline.C:
		t.Fatal("lifetime finalization did not finish after server stop")
	}
	if local != 1 {
		t.Fatalf("cleanup refusal returned local status %d, want 1", local)
	}
	status := finishCancellation()
	data, err := os.ReadFile(diagnostics.Name())
	if err != nil {
		t.Fatal(err)
	}
	return status, string(data)
}

func TestVerifyFinalRefusalBeforeStopSignal(t *testing.T) {
	f := newFixture(t)
	f.git("worktree", "lock", f.workspace)
	state := outcomeState(t, f)
	err := state.initialize()
	if err == nil || !strings.Contains(err.Error(), "registered worktree is locked or prunable") {
		t.Fatalf("initialization did not retain the real locked-worktree refusal: %v", err)
	}
	state.Refusal = err.Error()
	statePath, stateID := saveOutcomeState(t, &state)
	complete, stop, err := startServerRegistry(&state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop() })
	status, out := finishBeforeStopSignal(t, &state, statePath, stateID, complete, stop)
	if status != 1 {
		t.Fatalf("later SIGTERM replaced verifyFinal refusal with status %d, want 1: %s", status, out)
	}
	if !strings.Contains(out, "cleanup refused or failed: registered worktree is locked or prunable") {
		t.Fatalf("finalization did not report the stored verifyFinal refusal: %s", out)
	}
	f.refused(status, out)
}

func TestCompleteRegistrationsRefusalBeforeStopSignal(t *testing.T) {
	f := newFixture(t)
	state := outcomeState(t, f)
	if err := state.initialize(); err != nil {
		t.Fatal(err)
	}
	statePath, stateID := saveOutcomeState(t, &state)
	complete, stop, err := startServerRegistry(&state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop() })
	request := filepath.Join(state.Scratch, ".ci-retire-state.servers", "rejected")
	if err := os.WriteFile(request, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(request, request+".ready"); err != nil {
		t.Fatal(err)
	}
	status, out := finishBeforeStopSignal(t, &state, statePath, stateID, complete, stop)
	if status != 1 {
		t.Fatalf("later SIGTERM replaced completeRegistrations refusal with status %d, want 1: %s", status, out)
	}
	ack, err := os.ReadFile(request + ".ack")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ack), "invalid character") || !strings.Contains(out, string(ack)) {
		t.Fatalf("finalization did not report the real registration refusal: ack %q, diagnostics %q", ack, out)
	}
	f.refused(status, out)
}
