// Command ci-size reads the CI of the tree in its working directory: R5's count of the jobs a run
// of ci.yaml gives a runner on each event of its on:, against 10 jobs; R1's trace of the conditions
// of ci.yaml and the workflows it calls; and the test runners' invocations.
//
//	ci-size [--conditions | --invocations] [--graph FILE] [--report]
//
// In a git work tree it reads the tree of git's index, which must not differ from HEAD. In a
// directory that is no git work tree, such as a test's runfiles, it reads the plain files under it,
// for the job count and --conditions only.
//
// With no flag it prints a jobs line for each event, then its reads of the job CI_EXEMPT_RIG_JOB
// names and of continue-on-error in the jobs ci-ok needs as PASS, REVIEW or FAIL lines, and exits
// 1 when an event's jobs pass 10, a computed matrix declares no largest leg count, or a read
// fails. --conditions prints each traced condition as PASS, REVIEW or FAIL, and exits 1 on a FAIL.
// --report exits 0 on those. --invocations prints each invocation that a step or a Bazel test
// target makes; it reads ci-graph.sh's graph file, --graph, whose default $CI_SIZE_GRAPH applies
// only in a tree that holds MODULE.bazel, and prints PARTIAL-GRAPH and exits 1 where the graph's
// pattern is not //..., since a partial dump can miss a test target.
//
// A refusal exits 2: two mode flags, a submodule, an index that differs from HEAD, a graph of
// another tree or of the wrong form, a CI_LARGEST_LEGS or CI_EXEMPT_RIG_JOB that the job count
// refuses, and a write to standard output or standard error that fails, as does a failure to end
// the git process that reads the index.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/ciruns"
)

const usage = "usage: ci-size [--conditions | --invocations] [--graph FILE] [--report]"

const jobLimit = 10

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// printer writes to w until a write fails; err holds that first failure, which run turns into exit
// status 2.
type printer struct {
	w   io.Writer
	err error
}

func (p *printer) printf(format string, args ...any) {
	if p.err != nil {
		return
	}
	_, p.err = fmt.Fprintf(p.w, format, args...)
}

func run(args []string, stdout, stderr io.Writer) int {
	out, errs := &printer{w: stdout}, &printer{w: stderr}
	status := measure(args, out, errs)
	if out.err != nil {
		return fail(errs, out.err)
	}
	if errs.err != nil {
		return 2
	}
	return status
}

func measure(args []string, stdout, stderr *printer) (code int) {
	flags := flag.NewFlagSet("ci-size", flag.ContinueOnError)
	flags.SetOutput(stderr.w)
	flags.Usage = func() { stderr.printf("%s\n", usage) }
	conds := flags.Bool("conditions", false, "trace every if: of ci.yaml and the workflows it calls")
	invocations := flags.Bool("invocations", false, "print each test runner's invocation")
	graphFile := flags.String("graph", "", "ci-graph.sh's graph file, which --invocations reads")
	report := flags.Bool("report", false, "exit 0 on the job limit, an unresolved job count and a FAIL")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *conds && *invocations || flags.NArg() > 0 {
		stderr.printf("%s\n", usage)
		return 2
	}
	t, err := openTree()
	if err != nil {
		return fail(stderr, err)
	}
	defer func() {
		if err := t.close(); err != nil {
			code = fail(stderr, err)
		}
	}()
	g := ciruns.NewGraph(t)
	switch {
	case *conds:
		return printReads(stdout, conditions(g), *report)
	case *invocations:
		status, err := listInvocations(g, t, *graphFile, stdout)
		if err != nil {
			return fail(stderr, err)
		}
		return status
	}
	lines, refused := countJobs(g)
	if len(refused) > 0 {
		for _, r := range refused {
			stderr.printf("ci-size: %s\n", r)
		}
		return 2
	}
	status := 0
	for _, j := range lines {
		if len(j.unresolved) > 0 {
			stdout.printf("jobs\t%s\tUNRESOLVED\t%s\n", j.event, strings.Join(j.unresolved, ","))
		} else {
			stdout.printf("jobs\t%s\t%d\n", j.event, j.n)
		}
		if (len(j.unresolved) > 0 || j.n > jobLimit) && !*report {
			status = 1
		}
	}
	return max(status, printReads(stdout, append(rigReads(g), continueOnErrorReads(g)...), *report))
}

// printReads prints each read as a PASS, REVIEW or FAIL line, and gives 1 where one fails and
// --report is not set.
func printReads(stdout *printer, reads []traced, report bool) int {
	status := 0
	for _, r := range reads {
		stdout.printf("%s\t%s\t%s\t%s\n", r.tag, r.place, r.text, r.reason)
		if r.tag == "FAIL" && !report {
			status = 1
		}
	}
	return status
}

func fail(stderr *printer, err error) int {
	stderr.printf("ci-size: %v\n", err)
	return 2
}
