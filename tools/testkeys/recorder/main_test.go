package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/record"
)

func fakeRunfiles(t *testing.T) (ran, outputs string) {
	t.Helper()
	runfiles := t.TempDir()
	outputs = t.TempDir()
	script := filepath.Join(runfiles, filepath.FromSlash(testPathCI))
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ran = filepath.Join(t.TempDir(), "ran")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"$@\" > \""+ran+"\"\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_SRCDIR", runfiles)
	t.Setenv("TEST_TMPDIR", t.TempDir())
	t.Setenv("TEST_UNDECLARED_OUTPUTS_DIR", outputs)
	t.Setenv("GO_TEST_RUN_FROM_BAZEL", "1")
	return ran, outputs
}

func runUntraced(t *testing.T, tracer, why string) {
	t.Helper()
	ran, outputs := fakeRunfiles(t)
	t.Setenv("LEGION_PREPUSH_STRACE", tracer)
	if got := run([]string{"pkg/x_test", "-test.run", "A"}); got != 3 {
		t.Fatalf("the recorder exited %d, want the test's 3", got)
	}
	if b, err := os.ReadFile(ran); err != nil || strings.TrimSpace(string(b)) != "pkg/x_test -test.run A" {
		t.Fatalf("test_path_ci ran with %q (%v), want the test and its arguments", b, err)
	}
	recs, err := record.Read(filepath.Join(outputs, filepath.FromSlash(record.RecordsPath)))
	if err != nil {
		t.Fatal(err)
	}
	if recs.Exit != 3 || recs.Base == nil || recs.Base.Complete || !strings.Contains(recs.Base.Reason, why) {
		t.Fatalf("the records are %+v, want the test's exit and why nothing was recorded (%q)", recs, why)
	}
}

func TestATestStraceCannotRunStillRunsWithItsResult(t *testing.T) {
	runUntraced(t, "", "strace did not run the test")
}

func TestATestThatRunsItsOwnStraceRunsUntraced(t *testing.T) {
	runUntraced(t, "/bin/false", "its own strace")
}
