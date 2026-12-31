// Command secondbuild is the test of a target of build (2), the hooked build without the fix
// (packages/envoy/scripts/lastseqfault.bzl):
//
//	secondbuild -build <dir> -listing <file> -wrapper <script> -package <package> -tests <selection> [-root <checkout>] [-runfiles <dir>] [<trial>...]
//
// It refuses to run as root, which reads a file whatever its mode, so that no trial's fault would
// land. It then reads the head at -root (the working directory by default) and fails where the
// runfiles (TEST_SRCDIR's _main by default) lack an input of build (2)
// (window.Head.SecondBuildInputs), the files -listing names among them, or where the build
// directory -build is not the build without the fix that the head's files decide
// (window.Head.CheckWithoutFixBuild). Outside the two-build window it then passes and runs
// nothing. Inside it, it runs -wrapper (packages/envoy/scripts/lastseqfault-without-fix.sh) with
// -build, -tests and -package, fails where the wrapper does, and judges what the wrapper's run
// left, since a wrapper that returns early or hides a failed trial exits 0: the output must show
// go test's pass of the test that declares each trial (window.CheckPassed), and the report must
// hold each <trial>, the full names of the trials that -tests selects, once and on build (2)
// (window.CheckReport). A census target names no <trial> and writes no report: its
// LASTSEQFAULT_SLICES names the trials it counts. It exits 1 on a finding and 2 on a usage error.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lastseqfault/window"
)

func main() {
	os.Exit(run(os.Args[1:], window.CurrentRecords(), os.Geteuid(), os.Stdout, os.Stderr))
}

const usage = "usage: secondbuild -build <dir> -listing <file> -wrapper <script> -package <package> -tests <selection> [-root <checkout>] [-runfiles <dir>] [<trial>...]\n       give each <trial> that -tests selects, or, for the census, none and LASTSEQFAULT_SLICES"

type target struct {
	build, listing, wrapper, pkg, tests string
	root, runfiles                      string
	trials, counted                     []string
}

func run(args []string, records window.Records, euid int, stdout, stderr io.Writer) int {
	var t target
	flags := flag.NewFlagSet("secondbuild", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&t.build, "build", "", "the build directory of build (2)")
	flags.StringVar(&t.listing, "listing", "", "the file listing the files the build directory was built from")
	flags.StringVar(&t.wrapper, "wrapper", "", "the script that runs the trials on the build directory")
	flags.StringVar(&t.pkg, "package", "", "the package of the trials, as forced-order.sh takes it")
	flags.StringVar(&t.tests, "tests", "", "the target's forced-order.sh -tests")
	flags.StringVar(&t.root, "root", ".", "the checkout's root")
	flags.StringVar(&t.runfiles, "runfiles", filepath.Join(os.Getenv("TEST_SRCDIR"), "_main"), "the runfiles' directory of this repository")
	err := flags.Parse(args)
	t.trials, t.counted = flags.Args(), strings.Fields(os.Getenv("LASTSEQFAULT_SLICES"))
	if err != nil || slices.Contains([]string{t.build, t.listing, t.wrapper, t.pkg, t.tests}, "") || (len(t.trials) == 0) == (len(t.counted) == 0) {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if err := t.check(records, euid, stdout, stderr); err != nil {
		fmt.Fprintf(stderr, "secondbuild: %v\n", err)
		return 1
	}
	return 0
}

func (t target) check(records window.Records, euid int, stdout, stderr io.Writer) error {
	if euid == 0 {
		return errors.New("a target of build (2) refuses root, which reads a file whatever its mode, so no trial could make a block unreadable: run it as another user")
	}
	head, err := window.ReadHead(t.root, window.LinkedConstGo)
	if err != nil {
		return fmt.Errorf("read the head: %w", err)
	}
	plan, err := head.Plan(records)
	if err != nil {
		return fmt.Errorf("plan the head's builds: %w", err)
	}
	listed, err := os.ReadFile(t.listing)
	if err != nil {
		return err
	}
	required, err := head.SecondBuildInputs(strings.Fields(string(listed)))
	if err != nil {
		return fmt.Errorf("read the second build's inputs: %w", err)
	}
	if missing := window.MissingInputs(t.runfiles, required); len(missing) > 0 {
		return fmt.Errorf("the target does not declare these inputs of build (2), each of which decides the window, the build without the fix or a trial it runs:\n%s", strings.Join(missing, "\n"))
	}
	build, err := head.CheckWithoutFixBuild(plan, t.build)
	if err != nil {
		return err
	}
	if !plan.Window {
		fmt.Fprintf(stderr, "secondbuild: the head is outside the two-build window (%s), so no trial runs on build (2)\n", plan.Why)
		return nil
	}
	return t.runTrials(build, stdout, stderr)
}

func (t target) runTrials(build window.Identity, stdout, stderr io.Writer) error {
	report := filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "lastseqfault-report.jsonl")
	if err := os.Remove(report); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove an earlier run's report, which each run appends to: %w", err)
	}
	var output bytes.Buffer
	wrapper := exec.Command(t.wrapper, t.build, t.tests, t.pkg)
	wrapper.Stdout, wrapper.Stderr = io.MultiWriter(stdout, &output), stderr
	if err := wrapper.Run(); err != nil {
		return fmt.Errorf("the run of %s failed: %w", t.wrapper, err)
	}
	found := window.CheckPassed(output.Bytes(), slices.Concat(t.counted, t.trials))
	if len(t.trials) > 0 {
		data, err := os.ReadFile(report)
		if err != nil {
			return fmt.Errorf("no trial ran: %w", err)
		}
		wrong, err := window.CheckReport(data, t.trials, build)
		if err != nil {
			return err
		}
		found = append(found, wrong...)
	}
	if len(found) > 0 {
		return errors.New(strings.Join(found, "\n"))
	}
	return nil
}
