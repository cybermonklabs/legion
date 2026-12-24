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
