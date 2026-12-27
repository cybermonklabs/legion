//go:build linux

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

const (
	heldRegistrationDeadline = 30 * time.Second
	registrationSettleWait   = 10 * time.Second
)

type heldRegistration struct {
	parent          lifetime
	registry        string
	secondWorkspace string
	first           <-chan error
	complete        func() error
	release         func()
}

func holdFirstRegistration(t *testing.T) *heldRegistration {
	t.Helper()
	f := newFixture(t)
	firstWorkspace := filepath.Join(f.root, "first-replay")
	secondWorkspace := filepath.Join(f.root, "second-replay")
	for _, workspace := range []string{firstWorkspace, secondWorkspace} {
		f.git("worktree", "add", "--quiet", "--detach", workspace, f.head)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(f.root, "held-git")
	makeFixtureFIFO(t, fifo)
	writer, err := os.OpenFile(fifo, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { writer.Close() })
	h := &heldRegistration{
		parent: lifetime{
			Repository: f.repository,
			Scratch:    f.scratch,
			Workspace:  f.workspace,
			Head:       f.head,
			Bazel:      f.raw,
			Protected:  paths{f.repository, f.protected, f.selected, f.complete},
		},
		registry:        filepath.Join(f.scratch, ".ci-retire-state.servers"),
		secondWorkspace: secondWorkspace,
		release: func() {
			t.Helper()
			if _, err := writer.WriteString(f.head + "\n"); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
		},
	}
	pidPath := filepath.Join(f.root, "held-git.pid")
	bin := filepath.Join(f.root, "git-bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	f.executable(filepath.Join(bin, "git"), "#!/bin/sh\n"+
		"if [ \"$PWD\" = "+shellQuote(firstWorkspace)+" ] && [ \"$*\" = 'rev-parse HEAD' ]; then\n"+
		"  printf '%s' \"$$\" > "+shellQuote(pidPath)+"\n"+
		"  exec bash -c 'exec -a \"\" /bin/cat' < "+shellQuote(fifo)+"\n"+
		"fi\n"+
		"exec "+shellQuote(git)+" \"$@\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	complete, stop, err := startServerRegistry(&h.parent)
	if err != nil {
		t.Fatal(err)
	}
	h.complete = complete
	t.Cleanup(func() {
		writer.Close()
		_ = stop()
	})
	h.first = h.publish(t, firstWorkspace, time.Now().Add(heldRegistrationDeadline))
	pid := waitPID(t, pidPath)
	deadline := time.NewTimer(registrationSettleWait)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		argv, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
		if err == nil && bytes.Equal(argv, []byte{0}) {
			return h
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatalf("held Git child argv = %q, want exactly one NUL byte (%v)", argv, err)
		}
	}
}

func (h *heldRegistration) publish(t *testing.T, workspace string, deadline time.Time) <-chan error {
	t.Helper()
	candidate := h.parent
	candidate.Workspace = workspace
	roots, err := recordPaths(candidate.Repository, candidate.Scratch, workspace, filepath.Join(workspace, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	candidate.Roots = roots
	published := make(chan error, 1)
	go func() {
		published <- publishRegistration(h.registry, registeredServer{Lifetime: candidate, Nested: true, Failed: true, Deadline: deadline})
	}()
	return published
}

func awaitRegistration(t *testing.T, name string, published <-chan error) error {
	t.Helper()
	deadline := time.NewTimer(registrationSettleWait)
	defer deadline.Stop()
	select {
	case err := <-published:
		return err
	case <-deadline.C:
		t.Fatalf("%s registration did not settle", name)
		return nil
	}
}

func TestConcurrentRegistrationsIgnoreEachOthersGitChild(t *testing.T) {
	h := holdFirstRegistration(t)
	second := h.publish(t, h.secondWorkspace, time.Now().Add(heldRegistrationDeadline))
	deadline := time.NewTimer(registrationSettleWait)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		claimed, err := filepath.Glob(filepath.Join(h.registry, "*.processing"))
		if err != nil {
			t.Fatal(err)
		}
		if len(claimed) == 2 {
			break
		}
		select {
		case err := <-second:
			t.Fatalf("second registration settled before both were claimed: %v", err)
		case <-deadline.C:
			t.Fatalf("registry holds %d claimed registrations, want 2", len(claimed))
		case <-ticker.C:
		}
	}
	h.release()
	if err := awaitRegistration(t, "held", h.first); err != nil {
		t.Errorf("held registration was refused: %v", err)
	}
	if err := awaitRegistration(t, "second", second); err != nil {
		t.Errorf("second registration was refused: %v", err)
	}
	if err := h.complete(); err != nil {
		t.Errorf("concurrent registrations prevent retirement: %v", err)
	}
}

func TestRegistrationDeadlineIncludesWaitForAnotherValidation(t *testing.T) {
	h := holdFirstRegistration(t)
	deadline := time.Now().Add(500 * time.Millisecond)
	err := awaitRegistration(t, "expiring", h.publish(t, h.secondWorkspace, deadline))
	if want := "server registration refused: server registration validation exceeded bound"; err == nil || err.Error() != want {
		t.Errorf("registration that waited past its deadline returned %v, want %s", err, want)
	}
	if time.Now().Before(deadline) {
		t.Error("waiting registration was refused before its deadline")
	}
	select {
	case err := <-h.first:
		t.Fatalf("held registration settled before its Git child was released: %v", err)
	default:
	}
	h.release()
	if err := awaitRegistration(t, "held", h.first); err != nil {
		t.Errorf("held registration was refused after another registration expired: %v", err)
	}
	if err := h.complete(); err == nil {
		t.Error("expired registration did not prevent retirement")
	}
}
