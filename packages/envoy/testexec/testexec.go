package testexec

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/programfile"
)

func WriteFile(name string, data []byte, perm os.FileMode) error {
	return programfile.Write(name, os.O_TRUNC, perm, bytes.NewReader(data))
}

func RunsBeside(t testing.TB, runs int, run func(i int) error) {
	t.Helper()
	forkBeside(t)
	countBusyRuns(t, runs, run)
}

func countBusyRuns(t testing.TB, runs int, run func(i int) error) {
	t.Helper()
	busy := 0
	var first error
	for i := range runs {
		switch err := run(i); {
		case errors.Is(err, syscall.ETXTBSY):
			busy++
			if first == nil {
				first = err
			}
		case err != nil:
			t.Fatalf("run %d of %d: %v", i+1, runs, err)
		}
	}
	if busy != 0 {
		t.Errorf("%d of %d runs were refused as busy (ETXTBSY) while the process forked; the first: %v", busy, runs, first)
	}
}

func forkBeside(t testing.TB) {
	t.Helper()
	forker, err := exec.LookPath("true")
	if err != nil {
		t.Fatalf("no true command to fork beside the test: %v", err)
	}
	skip, fail := busyRunVerdict(runHeldOpen(t), os.Getenv("GITHUB_ACTIONS") == "true")
	if fail != "" {
		t.Fatal(fail)
	}
	if skip != "" {
		t.Skip(skip)
	}
	var stop atomic.Bool
	var forks sync.WaitGroup
	for range 8 {
		forks.Go(func() {
			for !stop.Load() {
				_ = exec.Command(forker).Run()
			}
		})
	}
	t.Cleanup(func() {
		stop.Store(true)
		forks.Wait()
	})
}

func busyRunVerdict(answer error, ci bool) (skip, fail string) {
	const blind = "so no run of this test can meet the fault it looks for"
	switch {
	case errors.Is(answer, syscall.ETXTBSY):
		return "", ""
	case answer == nil:
		reason := "this kernel ran a program this process held open for writing rather than refuse it with ETXTBSY, as gVisor does, " +
			blind + "; run it on a native Linux kernel, which refuses such a run (a build pod's --class build-nosandbox-spot)"
		if ci {
			return "", reason + "; CI's runners run Linux, so this runner is broken"
		}
		return reason, ""
	default:
		return "", "a run of a program this process held open for writing answered " + answer.Error() +
			", neither ETXTBSY nor a run, " + blind
	}
}

func runHeldOpen(t testing.TB) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "held-open")
	if err := programfile.Write(path, os.O_EXCL, 0o700, strings.NewReader("#!/bin/sh\nexit 0\n")); err != nil {
		t.Fatalf("write the program the kernel's refusal is read from: %v", err)
	}
	held, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("hold the program open for writing: %v", err)
	}
	defer held.Close()
	return exec.Command(path).Run()
}

func RequireGuarded(t testing.TB, root string) {
	t.Helper()
	offences, err := Unguarded(root)
	if err != nil {
		t.Fatalf("read the module's Go files: %v", err)
	}
	if len(offences) > 0 {
		t.Fatalf("%d writes of a file that runs can meet a fork beside it:\n\t%s\n"+
			"write each with programfile.Write, or with testexec.WriteFile in a test (docs/testing/a-file-a-test-runs.md at the repository's root, \"A file a test runs\")",
			len(offences), strings.Join(offences, "\n\t"))
	}
}
