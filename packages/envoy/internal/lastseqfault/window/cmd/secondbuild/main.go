// Command secondbuild is the check a target of build (2), the hooked build without the fix, runs
// around its trials (packages/envoy/scripts/lastseqfault-without-fix.sh):
//
//	secondbuild inputs -build <dir> -listing <file> [-root <checkout>] [-runfiles <dir>]
//	secondbuild report -build <dir> -tests <selection> -report <file>
//
// inputs reads the head at -root (the working directory by default), fails where the runfiles
// (TEST_SRCDIR's _main by default) lack an input of build (2) (window.Head.SecondBuildInputs), the
// files -listing names among them, or where the build directory -build is not the build without the
// fix that the head's files decide (window.CheckWithoutFixBuild), and otherwise prints open or
// closed, the window. report checks the report a target wrote (window.CheckReport) against the
// source digest -build records. Each exits 1 on a finding and 2 on a usage error.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/internal/lastseqfault/window"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

const usage = "usage: secondbuild inputs -build <dir> -listing <file> [-root <checkout>] [-runfiles <dir>]\n       secondbuild report -build <dir> -tests <selection> -report <file>"

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	flags := flag.NewFlagSet("secondbuild "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	build := flags.String("build", "", "the build directory of build (2)")
	switch args[0] {
	case "inputs":
		listing := flags.String("listing", "", "the file listing the files the build directory was built from")
		root := flags.String("root", ".", "the checkout's root")
		runfiles := flags.String("runfiles", filepath.Join(os.Getenv("TEST_SRCDIR"), "_main"), "the runfiles' directory of this repository")
		if flags.Parse(args[1:]) != nil || *build == "" || *listing == "" || flags.NArg() > 0 {
			fmt.Fprintln(stderr, usage)
			return 2
		}
		return inputs(*root, *runfiles, *build, *listing, stdout, stderr)
	case "report":
		tests := flags.String("tests", "", "the target's forced-order.sh -tests")
		report := flags.String("report", "", "the report the target wrote")
		if flags.Parse(args[1:]) != nil || *build == "" || *tests == "" || *report == "" || flags.NArg() > 0 {
			fmt.Fprintln(stderr, usage)
			return 2
		}
		return reportCheck(*build, *tests, *report, stderr)
	}
	fmt.Fprintln(stderr, usage)
	return 2
}

func inputs(root, runfiles, build, listing string, stdout, stderr io.Writer) int {
	head, err := window.ReadHead(root, window.LinkedConstGo)
	if err != nil {
		fmt.Fprintf(stderr, "secondbuild: read the head: %v\n", err)
		return 1
	}
	plan, err := head.Plan(window.CurrentRecords())
	if err != nil {
		fmt.Fprintf(stderr, "secondbuild: plan the head's builds: %v\n", err)
		return 1
	}
	listed, err := os.ReadFile(listing)
	if err != nil {
		fmt.Fprintf(stderr, "secondbuild: %v\n", err)
		return 1
	}
	required, err := head.SecondBuildInputs(strings.Fields(string(listed)))
	if err != nil {
		fmt.Fprintf(stderr, "secondbuild: read the second build's inputs: %v\n", err)
		return 1
	}
	if missing := window.MissingInputs(runfiles, required); len(missing) > 0 {
		fmt.Fprintf(stderr, "secondbuild: the target does not declare these inputs of build (2), each of which decides the window, the build without the fix or a trial it runs:\n%s\n", strings.Join(missing, "\n"))
		return 1
	}
	if err := window.CheckWithoutFixBuild(plan, build); err != nil {
		fmt.Fprintf(stderr, "secondbuild: %v\n", err)
		return 1
	}
	fmt.Fprintf(stderr, "secondbuild: %s\n", plan.Why)
	if plan.Window {
		fmt.Fprintln(stdout, "open")
	} else {
		fmt.Fprintln(stdout, "closed")
	}
	return 0
}

func reportCheck(build, tests, report string, stderr io.Writer) int {
	digest, err := window.ReadSourceDigest(build)
	if err != nil {
		fmt.Fprintf(stderr, "secondbuild: %v\n", err)
		return 1
	}
	data, err := os.ReadFile(report)
	if err != nil {
		fmt.Fprintf(stderr, "secondbuild: no trial ran: %v\n", err)
		return 1
	}
	found, err := window.CheckReport(data, tests, digest)
	if err != nil {
		fmt.Fprintf(stderr, "secondbuild: %v\n", err)
		return 1
	}
	for _, f := range found {
		fmt.Fprintf(stderr, "secondbuild: %s\n", f)
	}
	if len(found) > 0 {
		return 1
	}
	return 0
}
