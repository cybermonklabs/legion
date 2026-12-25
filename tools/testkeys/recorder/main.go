// Command recorder records what each test of a Go test target used, for the runs that set it as
// their --run_under: the scheduled full run of main (bazel/full-suite.sh), whose passes no pull
// request can write. It takes the place of --config=ci's //bazel/sh:test_path_ci, which it runs.
//
//	recorder <test> [<argument>...]
//
// A Go test's public target sets GO_TEST_RUN_FROM_BAZEL=1. For one, the recorder runs
// test_path_ci with the test and its arguments under strace, with TESTKEYS_MARKS=1, through which
// the inner binary that Legion's rules_go patch builds marks each top-level test's start and end,
// and writes what each test used to the action's undeclared outputs, where testkeys ci reads it.
// Any other test runs as test_path_ci runs it. The test runs with the recorder's environment and
// working directory, the runfiles root of the main repository, and the recorder exits with its
// status. When strace does not start the test, the test runs without it and the record says why:
// the recorder never changes a test's result.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/sjawhar/legion/tools/testkeys/internal/record"
)

const (
	testPathCI = "_main/bazel/sh/test_path_ci"
	strace     = "_main/bazel/tools/prepush-strace/bin/strace"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	runfiles := os.Getenv("TEST_SRCDIR")
	if len(args) == 0 || runfiles == "" {
		fmt.Fprintln(os.Stderr, "usage: recorder <test> [<argument>...], as a test's --run_under")
		return 2
	}
	command := filepath.Join(runfiles, testPathCI)
	if os.Getenv("GO_TEST_RUN_FROM_BAZEL") != "1" {
		if err := syscall.Exec(command, append([]string{command}, args...), os.Environ()); err != nil {
			fmt.Fprintln(os.Stderr, "recorder:", err)
		}
		return 127
	}
	signal.Ignore(syscall.SIGTERM)
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "recorder:", err)
		return 2
	}
	o := record.Options{
		Strace: filepath.Join(runfiles, strace),
		Binary: command,
		Args:   args,
		Layout: record.Layout{Root: dir, Runfiles: runfiles, Dir: dir},
		Work:   filepath.Join(os.Getenv("TEST_TMPDIR"), "testkeys"),
		Marks:  true,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	}
	var recs *record.Records
	why := "the test runs its own strace (LEGION_PREPUSH_STRACE), which cannot trace under another tracer"
	if os.Getenv("LEGION_PREPUSH_STRACE") == "" {
		recs, why = traced(o)
	}
	if recs == nil {
		recs = &record.Records{Format: record.Format, Mode: "normal", Exit: untraced(o),
			Base: &record.Inputs{Format: record.Format, Reason: why}}
	}
	if outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); outputs != "" {
		if err := recs.Write(filepath.Join(outputs, filepath.FromSlash(record.RecordsPath))); err != nil {
			fmt.Fprintln(os.Stderr, "recorder: write the records:", err)
		}
	}
	return recs.Exit
}

func traced(o record.Options) (*record.Records, string) {
	recs, err := record.Normal(context.Background(), o)
	if !record.Started(o.TracePath("normal")) {
		if err == nil {
			err = errors.New("its trace shows no start of the test")
		}
		return nil, fmt.Sprintf("strace did not run the test: %v", err)
	}
	if err != nil {
		recs.Base = &record.Inputs{Format: record.Format, Reason: err.Error()}
	}
	return recs, ""
}

func untraced(o record.Options) int {
	cmd := exec.Command(o.Binary, o.Args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, o.Stdout, o.Stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		return exitErr.ExitCode()
	case err != nil:
		fmt.Fprintln(os.Stderr, "recorder:", err)
		return 127
	}
	return 0
}
