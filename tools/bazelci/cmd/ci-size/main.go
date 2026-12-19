// Command ci-size counts the CI code of the tree of git's index in its working directory, and the
// jobs a run of ci.yaml gives a runner, against spec R6's 5,000 lines and R5's 10 jobs; it traces
// R1's conditions and lists the test runners' invocations.
//
//	ci-size [--list | --conditions | --invocations] [--graph FILE] [--report [--leg-floor CLASS=N]...]
//
// With no flag it prints lines, files, release-total and shared, a jobs line for each event of
// ci.yaml's on:, and each UNRESOLVED path, not-followed path, UNRESOLVED-PROGRAM and refusal.
// --list adds a row for each counted, release, shared and not-counted file. --conditions prints
// each traced condition as PASS, REVIEW or FAIL. --invocations prints each test runner's
// invocation that a step or a Bazel test target makes, reading their scripts in run order, and
// prints a run whose selection holds a value it cannot read as not-followed.
//
// The count reads code of another repository only where the tree pins it by a full SHA and the
// count is given a fetched copy, and this count is given none: every such use prints UNRESOLVED.
//
// --graph names ci-graph.sh's graph file; its default, $CI_SIZE_GRAPH, applies only in a tree
// that holds MODULE.bazel. A graph of another tree, an index that differs from HEAD, a submodule,
// two mode flags and a graph file of the wrong form exit 2; a graph whose pattern is not //...
// prints PARTIAL-GRAPH and exits 1. --report exits 0 on the 5,000-line and 10-job limits alone,
// an unresolved job count among them, and on a FAIL that a key of a computed matrix causes; with
// --leg-floor, a declared largest leg count below its floor prints FLOOR and fails.
//
// A write to standard output or standard error that fails exits 2 whatever the count found, as
// does a failure to end the git process that reads the index or to remove the count's temporary
// files.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/ciruns"
)

const usage = "usage: ci-size [--list | --conditions | --invocations] [--graph FILE] [--report [--leg-floor CLASS=N]...]"

const (
	lineLimit = 5000
	jobLimit  = 10
)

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
	list := flags.Bool("list", false, "also print a row for each file")
	conds := flags.Bool("conditions", false, "trace every if: of ci.yaml and the workflows it calls")
	invocations := flags.Bool("invocations", false, "print each test runner's invocation")
	graphFile := flags.String("graph", "", "ci-graph.sh's graph file")
	report := flags.Bool("report", false, "exit 0 on the line and job limits alone")
	floors := map[string]int{}
	flags.Func("leg-floor", "CLASS=N: fail a declared largest leg count of CLASS below N", func(v string) error {
		class, n, ok := strings.Cut(v, "=")
		count, err := strconv.Atoi(n)
		if !ok || class == "" || err != nil {
			return fmt.Errorf("want CLASS=N, not %q", v)
		}
		floors[class] = count
		return nil
	})
	if err := flags.Parse(args); err != nil {
		return 2
	}
	modes := 0
	for _, m := range []bool{*list, *conds, *invocations} {
		if m {
			modes++
		}
	}
	if modes > 1 || flags.NArg() > 0 || len(floors) > 0 && !*report {
		stderr.printf("%s\n", usage)
		return 2
	}
	tree, err := openTree()
	if err != nil {
		return fail(stderr, err)
	}
	g := ciruns.NewGraph(tree)
	defer func() {
		if err := errors.Join(g.Close(), tree.close()); err != nil {
			code = fail(stderr, err)
		}
	}()
	if *conds {
		status := 0
		for _, t := range conditions(g) {
			stdout.printf("%s\t%s\t%s\t%s\n", t.tag, t.place, t.text, t.reason)
			if t.tag == "FAIL" && (!*report || !t.matrixOnly) {
				status = 1
			}
		}
		return status
	}
	graph, err := chooseGraph(g, *graphFile)
	if err != nil {
		return fail(stderr, err)
	}
	c := &counter{g: g, graph: graph}
	if !*invocations {
		if c.inv, err = readInventory(g); err != nil {
			return fail(stderr, err)
		}
	}
	if err := c.count(); err != nil {
		return fail(stderr, err)
	}
	status := 0
	partial := func() {
		if graph != nil && graph.pattern != "//..." && graph.pattern != "none" {
			stdout.printf("PARTIAL-GRAPH\t%s\n", graph.pattern)
			status = 1
		}
	}
	if *invocations {
		printInvocations(stdout, c.invocations())
		partial()
		return status
	}
	lines, files := c.totals()
	stdout.printf("lines\t%d\nfiles\t%d\n", lines, files)
	relLines := 0
	for f := range c.release {
		relLines += c.lines(f)
	}
	stdout.printf("release-total\t%d\t%d\nshared\t%d\n", relLines, len(c.release), len(c.shared))
	limits := lines > lineLimit
	jobs, counter := countJobs(g)
	for _, j := range jobs {
		if len(j.unresolved) > 0 {
			stdout.printf("jobs\t%s\tUNRESOLVED\t%s\n", j.event, strings.Join(j.unresolved, ","))
			limits = true
		} else {
			stdout.printf("jobs\t%s\t%d\n", j.event, j.n)
			limits = limits || j.n > jobLimit
		}
	}
	if limits && !*report {
		status = 1
	}
	for _, r := range counter.refused {
		stdout.printf("REFUSED\t%s\n", r)
		status = 1
	}
	if *report {
		for _, line := range counter.floors(floors) {
			stdout.printf("%s\n", line)
			status = 1
		}
	}
	for _, f := range c.unchecked {
		stdout.printf("RELEASE-CHECKED\t%s\tno release workflow runs it\n", f)
		status = 1
	}
	for _, u := range c.unresolved() {
		tag := "not-followed"
		if u.InStep() {
			tag = "UNRESOLVED"
			status = 1
		}
		stdout.printf("%s\t%s\t%s\t%s\n", tag, u.Path, u.Reason, u.Why)
	}
	for _, p := range c.unresolvedPrograms {
		stdout.printf("UNRESOLVED-PROGRAM\t%s\n", p)
		status = 1
	}
	partial()
	if *list {
		c.printRows(stdout)
	}
	return status
}

func fail(stderr *printer, err error) int {
	stderr.printf("ci-size: %v\n", err)
	return 2
}

func printInvocations(out *printer, invs []ciruns.Invocation) {
	seen := map[string]bool{}
	for _, inv := range invs {
		var env []string
		for _, k := range sortedMap(inv.Env) {
			env = append(env, k+"="+ciruns.Quote(inv.Env[k]))
		}
		var args []string
		for _, a := range inv.Args {
			args = append(args, ciruns.Quote(a))
		}
		key := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s", inv.Runner, inv.Where, inv.Cwd, strings.Join(env, " "), strings.Join(args, " "), inv.Files)
		// The same run, met both as a wrapper's command and through the wrapper's own text, is one
		// invocation; the first reason found stands.
		if !seen[key] {
			seen[key] = true
			tag := "invocation"
			if inv.NotFollowed {
				tag = "not-followed"
			}
			out.printf("%s\t%s\t%s\n", tag, key, inv.Why)
		}
	}
}

// row is one listed file.
type row struct {
	kind   string
	lines  int
	path   string
	reason string
}

func sortRows(rows []row) {
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		if a.lines != b.lines {
			return a.lines > b.lines
		}
		return a.path < b.path
	})
}

func (c *counter) printRows(out *printer) {
	sortRows(c.rows)
	for _, r := range c.rows {
		out.printf("%s\t%d\t%s\t%s\n", r.kind, r.lines, r.path, r.reason)
	}
	var rel []row
	for f, why := range c.release {
		rel = append(rel, row{"release", c.lines(f), f, why})
	}
	sortRows(rel)
	for _, r := range rel {
		out.printf("release\t%d\t%s\t%s\n", r.lines, r.path, r.reason)
	}
	var shared []row
	for f, src := range c.shared {
		shared = append(shared, row{"shared-counted", c.lines(f), f, "a release workflow and " + src + " both run it"})
	}
	sortRows(shared)
	for _, r := range shared {
		out.printf("shared-counted\t%d\t%s\t%s\n", r.lines, r.path, r.reason)
	}
	sortRows(c.notCounted)
	for _, r := range c.notCounted {
		out.printf("not-counted\t%d\t%s\t%s\n", r.lines, r.path, r.reason)
	}
}
