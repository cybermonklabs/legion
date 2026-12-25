package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/testkeys/internal/record"
)

func recordCommand(ctx context.Context, root string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("record", flag.ContinueOnError)
	strace := fs.String("strace", os.Getenv("TESTKEYS_STRACE"), "the strace binary (default: TESTKEYS_STRACE, else strace on PATH)")
	out := fs.String("o", "records.json", "the records file to write")
	alone := fs.Bool("alone", false, "run each top-level test in a process of its own, rather than all of them in one run")
	runfiles := fs.String("runfiles", "", "the runfiles directory, when the binary runs from one")
	rootDir := fs.String("root", root, "the directory record paths are named from (default: the repository's root)")
	work := fs.String("work", "", "the directory for the traces (default: a new temporary directory)")
	marks := fs.Bool("marks", false, "the binary is a rules_go test with Legion's patch, which marks each top-level test's start and end")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: testkeys record [flags] -- <test binary> [<argument>...]")
	}
	if *strace == "" {
		*strace = "strace"
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	if *work == "" {
		if *work, err = os.MkdirTemp("", "testkeys-record-"); err != nil {
			return err
		}
		defer os.RemoveAll(*work)
	}
	binary, err := filepath.Abs(fs.Arg(0))
	if err != nil {
		return err
	}
	o := record.Options{
		Strace: *strace,
		Binary: binary,
		Args:   fs.Args()[1:],
		Layout: record.Layout{Root: *rootDir, Runfiles: *runfiles, Dir: dir},
		Work:   *work,
		Marks:  *marks,
		Stdout: stdout,
		Stderr: stderr,
	}
	if !*marks {
		o.Args = withTestV(o.Args)
	}
	var recs *record.Records
	if *alone {
		names, lerr := record.List(ctx, o)
		if lerr != nil {
			return lerr
		}
		recs, err = record.Alone(ctx, o, names)
	} else {
		recs, err = record.Normal(ctx, o)
	}
	if err != nil {
		return err
	}
	if err := recs.Write(*out); err != nil {
		return err
	}
	complete := 0
	for _, in := range recs.Tests {
		if in.Complete {
			complete++
		}
	}
	fmt.Fprintf(stderr, "testkeys: %s run: %d tests recorded, %d with a complete record; %.1fs traced, %.1fs reading the traces\n",
		recs.Mode, len(recs.Tests), complete, recs.Seconds, recs.Reduce)
	if recs.Exit != 0 {
		return fmt.Errorf("the test binary exited %d", recs.Exit)
	}
	return nil
}

func withTestV(args []string) []string {
	if slices.ContainsFunc(args, func(a string) bool {
		a = strings.TrimLeft(a, "-")
		return a == "test.v" || strings.HasPrefix(a, "test.v=")
	}) {
		return args
	}
	return append([]string{"-test.v=test2json"}, args...)
}
