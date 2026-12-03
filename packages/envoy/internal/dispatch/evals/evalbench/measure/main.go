// Command measure is the instrument of the eval registry's measurement Job (dispatch://INFRA-2916,
// checks k2, k8, k13 and k16), run by evalbench/run.sh against a server booted on the evalbench
// fixture. It prints one RESULT line per measurement and a FAIL line for each one that misses its
// budget or its rule, and exits 1 when any did.
//
//	measure wait  -mode head -database <url> -url <server>
//	measure paint -mode head -database <url> -url <server> -token <token> \
//	  -server-log <the server's stderr> -pg-log <Postgres's jsonlog file> [-run <n> -runs-file <file>]
//	measure runs  -runs <n> -runs-file <file>
//	measure compare -runs <n> -runs-file <the head's file> -main-runs-file <main's file> -base <commit> -node <node>
//
// -mode is head, base, failure-day, base-failure-day or base-delivery: failure-day is this head
// over the fixture with a failure day added to it (evalbench.AddFailureDay), whose paint is the
// Delivery timeline's alone; base is the base, main at the commit this head merges (git merge-base
// <head> origin/main), base-failure-day the base over the same history with the failure day added,
// and base-delivery head mode's main arm (job.sh): the base's server over the fixture as
// evalbench's -base loads it, whose paint is this head's Delivery timeline reads made of it.
//
// wait polls the database until the server's consumers have caught up with the fixture: the
// Legion facts consumer has read every project whole under the running build and passed every
// feed's head, and (this head) the day-row refresher has passed its feeds' heads, done every walk,
// served every family's rows under the running build (eval_days_serving) with no rebuild building
// and built every project's stored figures through today's last end day, and the keyword fill's
// cursor stands at the newest event, which evalbench's load leaves it at as of the load, so it has
// only the server's own later events to follow (consumerState.caughtUp). At the base it waits for
// those of the facts consumer and the fill the base's catalog holds the tables of, and for the
// refresher where the catalog holds every one of this head's derived tables, as main's does once a
// merge of main brings this head's migrations (evalfixture.BaseMode, the rule by which evalbench
// loads such a base in this head's mode). Where the server runs the fill it prints how long that
// took.
//
// paint is the first paint after a restart: the reads the page makes, each with the database time
// of its statements (pg_stat_statements' total_exec_time, reset before each), the handler's
// elapsed_ms from the access log (or the live hub's recompute line for a live view), and the
// gzip size of its body; then `explain (analyze, buffers)` of every statement each read ran, with
// the parameters the server bound, which Postgres's statement log holds. At this head the reads
// are GET /api/v1/projects/INFRA/evals at 84 days with an 84-day compare range and at 28 days with
// none, each with no repository and with one, and an evals view snapshot over /ws/live, then the
// Delivery timeline's first paint (GET /api/v1/delivery/timeline at 84 days with the compare
// range's GET /api/v1/delivery/measures beside it, and at 28 days), followed by k2's six
// statements and its refusals and controls, k13's run-jobs rule over every read of the paint, its
// named-jobs read and its open-P0 read, a record at this slice (openP0Record), k16's hand folds,
// and the probe of the 84-day compare read's stored-figures statements (probe.go). In mode
// failure-day they are the Delivery timeline's reads alone, over the same windows, one of which
// holds the failure day, with k13's run-jobs rule and the failure day the database holds. At the
// base (-mode base) they are the base Delivery page's
// first paint at 84 days with a compare range, the timeline view of the window and the measures
// view of the compare range, and the timeline view of the 28-day window, which no database or
// server budget judges (baseCases) and whose bodies are held to the first paint's 300 KB (k8's
// size control), with the base's database time recorded beside this head's budget and the base
// statements k13's control names; in mode base-failure-day, the same reads over the history with
// the failure day added, their bodies judged by no budget, with the failure day the database holds.
// In mode base-delivery they are this head's Delivery timeline reads, the same routes and windows,
// made of the base's server under no budget (mainCases), judged by their answer, their own
// statements and their plans alone, and recorded for compare, and after the first run's paint
// k13's open-P0 read of the base's database, printed as the same record with its plan as this
// head prints its own (openP0Record); that mode's lines carry arm=main.
// Every Delivery read's answer is printed as the history it shows: its pull requests, those
// attributed to an issue, by the issue's project, and the measures' per-PR total and deploys; the
// base's control fails on a page that shows no pull request attributed to an issue, or none in its
// measures. -info measures the first paint alone and judges no budget, for the round after a
// Postgres restart that the Job records for information: its lines are INFO lines, a rule it
// misses is an INFO-FAIL line, which no verdict counts, and it exits 0. -ten-times says the fixture
// is at ten times the stated run rate. There a database time over its budget (150 ms at 84 days
// with a compare range, 60 ms at 28 days, a read's, a group's or a run's), which the root's R14
// and k8 state at the stated rate, prints a RECORD line, which no verdict counts, with the budget
// beside the time: at ten times the database time is judged by the head's reads set beside the
// base's, and that of a read of a marked cut's first paint, made before its fold or after it,
// counts inside its 0.4 s of server time (judgeStaleReads). The first paint's limit (the server
// time of 0.4 s and the body of 300 KB compressed), which R14 holds at ten times too, the 0.4 s of
// the reads of a marked cut's first paint, and every rule that is not a budget still fail. The
// Delivery group (timelineCases: the 84-day timeline with its compare range's measures, against
// 150 ms together, and the 28-day timeline, against 60 ms)
// prints a RECORD line over its budget at either rate and in every mode a head runs: at this slice
// it times main's /api/v1/delivery reads that Slice 9 (#3976) replaces, which no bound of the
// evals' first paint bounds, so it is a record judged beside main at the base (compare), and Slice
// 9 makes it a gate again (INFRA-6238 Verification v13 k3). k13's open-P0 read (the unowned-P0
// list, which k13 held to issues_open_p0 alone) prints a RECORD line after its plan in both arms
// and fails nothing at this slice (openP0Record, INFRA-6238 Verification v14 k3).
//
// -run n tags each RESULT and FAIL line of the paint with run=n, one of the first paint's runs
// (k8: run.sh paints this head's first paint EVALBENCH_PAINT_RUNS times, 8 by default, each as the
// first requests after a fresh start of the server, and the base's as many times as it is asked
// for, once by default), and -runs-file appends the run's reads to a
// file. k2's statements and controls, k13's named-jobs read and open-P0 read, k16's day rows by
// repository and hand folds, the probe, k16's fallback, its move of the default repository and its
// held writes are measured in run 1 alone, after its paint; the reads of every run are judged by
// their budgets, and by k8's and k13's rules over their plans. runs then prints, for each read and
// each group of reads, its database time in each run with the median and the maximum of the runs,
// and fails one over its budget in any run (runs.go). -now is the day the paint's windows end on,
// the end of the history the generator wrote (job.sh's EVALBENCH_NOW), and -node the node the run
// is on (run.sh passes the Job's EVALBENCH_NODE), which the lines of k16's fallback, move and held
// writes name.
//
// compare is k3's judgement of the Delivery group (judgeAgainstMain): it reads the head's runs file
// (-runs-file) and the main arm's (-main-runs-file, mode base-delivery's), each of -runs runs, and
// for each Delivery read and the group's sum prints both arms' database times, the head's median
// and main's largest, -base and -node, and fails a read whose head median is above main's largest.
//
// Each paint prints, after its paint line, the cache Postgres runs on (a cache-settings line:
// shared_buffers and effective_cache_size as current_setting reports them), and each timed read a
// cache-read line, its own statements' exact hit share from pg_stat_statements (capture.go's
// cacheReadLine). Each group of reads made back to back (window=group) and each timed write k16
// makes (window=write) prints one cache-window line (capture.go's cacheWindowLine) of the deltas of
// pg_stat_database, pg_statio_user_tables and pg_statio_user_indexes, as INFRA-979's architect
// ruled (dispatch://INFRA-6238/comment/082ea23f-74af-46ae-861c-95c5d36cd434, condition 1), so a
// reader can tell a read or write that missed Postgres's buffers from slow code. A window takes its
// after-snapshot flushWait (11 s) after its group or write ends, and no wait runs between two reads
// of a group, which keeps the reads' spacing as it was
// (dispatch://INFRA-6238/comment/96fc59e0-e5d7-4546-b971-ab5ea448fbc5). The lines are records:
// they fail nothing and change no verdict, budget or timing judgement.
//
// The server runs background loops that touch the database between requests and beside them. A
// statement counts for a read only where the statement log shows the read running it, within the
// read's span: a read of the eval list, which the server answers in one read-only transaction,
// runs the statements of that transaction; any other read, the statements on its backends, those
// that ran a statement the background does not run (ownAndBackground). What the background runs is
// told by a catalogue taken first, every statement the database ran in a quiet window before any
// read, with no request in flight, and by what writes, which no read does. A statement the log
// shows elsewhere is background whatever the catalogue says: the live hub's and the event
// horizon's statements, which the evals view's subscription starts beside its read, or a refold
// after a fold. Each read's RESULT line names how many catalogued statements it counted as its own,
// and how many statements and how much time it set aside as background, beside the total of
// everything that ran while it was in flight.
package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// report collects what one invocation measured: each line it printed, the text of each FAIL line
// (fails) and of each RECORD line (records). tag, where it is set, follows the prefix of every
// RESULT, FAIL and RECORD line: " run=3" for the third of the first paint's runs, and " arm=main"
// before it in mode base-delivery, head mode's main arm. An -info invocation's prefix is INFO, and
// it writes a rule it misses as an INFO-FAIL line, which no verdict counts (job.yaml's reads
// `^FAIL`). tenTimes is -ten-times: the fixture is at ten times the stated run rate, where no check
// gates the database-time budgets (overStated).
type report struct {
	prefix   string
	tag      string
	tenTimes bool
	fails    []string
	records  []string
}

// result prints one measurement.
func (r *report) result(format string, args ...any) {
	fmt.Printf(r.prefix+r.tag+" "+format+"\n", args...)
}

// fail prints one measurement that missed its budget or its rule, and marks the run failed.
func (r *report) fail(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	r.fails = append(r.fails, line)
	word := "FAIL"
	if r.prefix == "INFO" {
		word = "INFO-FAIL"
	}
	fmt.Printf("%s%s %s\n", word, r.tag, line)
}

// overStated prints one database time over its budget, which the root's R14 and k8 state at the
// stated run rate, the line naming the budget beside the time: a FAIL line, or a RECORD line
// (record) where no check gates the budget. At ten times the stated run rate (tenTimes) none does:
// there the first paint's database time is judged by the head's reads set beside the base's, and
// that of a read of a marked cut's first paint counts inside its 0.4 s of server time
// (judgeStaleReads). On the Delivery group (delivery: a read of timelineCases or their
// group), in every mode and at either rate, none does at this slice: the group times main's
// /api/v1/delivery/timeline and /api/v1/delivery/measures reads that Slice 9 (#3976) replaces, and
// k3 judges the head's median of them beside main's largest at the merge base instead
// (judgeAgainstMain) until Slice 9 makes the group a gate again (INFRA-6238 Verification v13 k3).
func (r *report) overStated(delivery bool, format string, args ...any) {
	if !r.tenTimes && !delivery {
		r.fail(format, args...)
		return
	}
	r.record(format, args...)
}

// record prints one measurement on a RECORD line, which no verdict counts (job.yaml's verdict
// reads `^FAIL`) and which leaves the run passed, and keeps its text among the records.
func (r *report) record(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	r.records = append(r.records, line)
	fmt.Printf("RECORD%s %s\n", r.tag, line)
}

// block prints text under a heading, each line indented, so a plan or a statement reads whole in
// the log.
func (r *report) block(heading, text string) {
	fmt.Println(heading)
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		fmt.Println("    " + line)
	}
}

// options is one invocation's flags.
type options struct {
	mode         string
	database     string
	url          string
	token        string
	serverLog    string
	pgLog        string
	project      string
	quiet        time.Duration
	catalog      time.Duration
	timeout      time.Duration
	info         bool
	run          int
	runs         int
	runsFile     string
	mainRunsFile string
	base         string
	now          time.Time
	node         string
}

const usage = "usage: measure wait|paint|runs|compare -mode head|failure-day|base|base-failure-day|base-delivery -database <url> -url <server> [flags]"

func main() {
	if len(os.Args) < 2 || !slices.Contains([]string{"wait", "paint", "runs", "compare"}, os.Args[1]) {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	command := os.Args[1]
	flags := flag.NewFlagSet(command, flag.ExitOnError)
	var o options
	flags.StringVar(&o.mode, "mode", "head", "head, this head's first paint; failure-day, this head's timeline once a failure day is added; base, the first paint of the base, main at the commit this head merges; base-failure-day, the base's over the history with a failure day added; or base-delivery, head mode's main arm, this head's Delivery timeline reads made of the base")
	flags.StringVar(&o.database, "database", "", "the Postgres URL the server reads, as a superuser (required): the instrument resets pg_stat_statements and sets the statement log")
	flags.StringVar(&o.url, "url", "", "the server's base URL")
	flags.StringVar(&o.token, "token", "", "the server's agent token (DISPATCH_AGENT_TOKEN)")
	flags.StringVar(&o.serverLog, "server-log", "", "the file the server's stderr is written to, which holds its access log")
	flags.StringVar(&o.pgLog, "pg-log", "", "Postgres's jsonlog file, which holds each statement with its parameters")
	flags.StringVar(&o.project, "project", "INFRA", "the project the first paint reads")
	flags.DurationVar(&o.quiet, "quiet", 30*time.Second, "how long after the restart the first window starts, so the boot's own passes have ended")
	flags.DurationVar(&o.catalog, "catalog", 65*time.Second, "how long the background catalogue is taken over: more than a minute, so every loop a quiet server runs on a minute's pace runs in it")
	flags.DurationVar(&o.timeout, "timeout", time.Hour, "how long wait polls before it fails")
	flags.BoolVar(&o.info, "info", false, "measure the first paint alone and judge no budget")
	flags.IntVar(&o.run, "run", 0, "paint: which of the first paint's runs this is, from 1, which tags its lines run=<n>; the checks after the paint are run 1's; 0 for a paint measured once")
	flags.StringVar(&o.runsFile, "runs-file", "", "paint: the file each run's reads are appended to; runs: the file it reads them from; compare: the head's")
	flags.IntVar(&o.runs, "runs", 0, "runs and compare: how many runs each file holds, numbered 1 to this")
	flags.StringVar(&o.mainRunsFile, "main-runs-file", "", "compare: the main arm's runs file (mode base-delivery's), which the head's Delivery reads are judged beside")
	flags.StringVar(&o.base, "base", "", "compare: the base the main arm built, main at the commit this head merges, which its lines name")
	now := flags.String("now", "", "paint: the UTC midnight the history the generator wrote ends at, RFC3339, which the paint's windows end on (job.sh's EVALBENCH_NOW); the current UTC midnight where unset")
	tenTimes := flags.Bool("ten-times", false, "the fixture is at ten times the stated run rate, where no check gates the database-time budgets stated at the stated rate: a read, a group or a run over one prints a RECORD line, not a FAIL line")
	flags.StringVar(&o.node, "node", "", "the node the run is on (run.sh passes the Job's EVALBENCH_NODE), which the lines of k16's fallback, move and held writes and of compare name; unnamed where empty")
	if err := flags.Parse(os.Args[2:]); err != nil {
		os.Exit(2)
	}
	o.now = time.Now().UTC().Truncate(24 * time.Hour)
	if *now != "" {
		at, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			fmt.Fprintf(os.Stderr, "measure: -now is an RFC3339 time, not %q: %v\n", *now, err)
			os.Exit(2)
		}
		o.now = at.UTC().Truncate(24 * time.Hour)
	}
	if o.mode != "head" && o.mode != "failure-day" && !atBase(o.mode) {
		fmt.Fprintf(os.Stderr, "measure: -mode is head, failure-day, base, base-failure-day or base-delivery, not %q\n", o.mode)
		os.Exit(2)
	}
	if command != "runs" && command != "compare" && (o.database == "" || o.url == "") {
		fmt.Fprintln(os.Stderr, usage+": name the database with -database and the server with -url")
		os.Exit(2)
	}
	r := &report{prefix: "RESULT", tenTimes: *tenTimes}
	if o.info {
		r.prefix = "INFO"
	}
	if o.mode == "base-delivery" {
		r.tag = " arm=main"
	}
	if command == "paint" && o.run > 0 {
		r.tag += fmt.Sprintf(" run=%d", o.run)
	}
	ctx := context.Background()
	var err error
	switch command {
	case "wait":
		err = wait(ctx, r, o)
	case "paint":
		if o.token == "" || o.serverLog == "" || o.pgLog == "" {
			fmt.Fprintln(os.Stderr, "measure: paint needs -token, -server-log and -pg-log")
			os.Exit(2)
		}
		if o.runsFile != "" && o.run < 1 {
			fmt.Fprintln(os.Stderr, "measure: paint with -runs-file needs -run, the run's number from 1")
			os.Exit(2)
		}
		err = paint(ctx, r, o)
	case "runs":
		if o.runsFile == "" || o.runs < 1 {
			fmt.Fprintln(os.Stderr, "measure: runs needs -runs-file and -runs, at least 1")
			os.Exit(2)
		}
		var runs []paintRun
		if runs, err = readRuns(o.runsFile); err == nil {
			judgeRuns(r, runs, o.runs)
		}
	case "compare":
		if o.runsFile == "" || o.mainRunsFile == "" || o.base == "" || o.runs < 1 {
			fmt.Fprintln(os.Stderr, "measure: compare needs -runs-file, -main-runs-file, -base and -runs, at least 1")
			os.Exit(2)
		}
		var head, atMain []paintRun
		if head, err = readRuns(o.runsFile); err == nil {
			if atMain, err = readRuns(o.mainRunsFile); err == nil {
				judgeAgainstMain(r, head, atMain, o.runs, o.base, cmp.Or(o.node, "unnamed"))
			}
		}
	}
	if err != nil {
		r.fail("%s: %v", command, err)
	}
	recorded := ""
	if len(r.records) > 0 {
		recorded = fmt.Sprintf(", %d RECORD lines, which no verdict counts (budgets no check gates at ten times the stated run rate, and at this slice the Delivery group's and k13's open-P0 read)", len(r.records))
	}
	if len(r.fails) > 0 {
		if o.info {
			fmt.Printf("%s%s %s: %d INFO-FAIL lines, for information\n", r.prefix, r.tag, command, len(r.fails))
			return
		}
		fmt.Printf("%s%s %s: %d FAIL lines%s\n", r.prefix, r.tag, command, len(r.fails), recorded)
		os.Exit(1)
	}
	fmt.Printf("%s%s %s: no FAIL line%s\n", r.prefix, r.tag, command, recorded)
}
