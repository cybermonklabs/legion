// Command loadgen is the Dispatch load-test harness: it seeds a local stack through Dispatch's
// API, runs one load step (sessions on NATS, an event generator, a request generator, dashboard
// live sockets, samplers and profiles) and renders the tables of one or more steps. stack.sh,
// run-step.sh and run-series.sh drive it; every endpoint and token comes from the stack's
// stack.json (guard.go).
package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
)

const usage = `usage: loadgen <command> [flags]

commands:
  proxy            TCP latency proxy (toward Postgres, or toward the listener for --envoy-rtt)
  seed             seed 4 projects, 1,000 issues and 8,000 comments through Dispatch; writes seed.json
  seed-refs        add production-shaped dispatch:// references to that seed: 1,000 cited documents
  seed-polls       add the polls run's fixtures to that seed (question blocks, copies, reply chains,
                   asks, messages, session answer windows) through Dispatch; writes polls-seed.json
  seed-lists       the list seed of dispatch://INFRA-7293 (listseed.Seed: 22,890 roster sessions, people
                   with 10,000 marks and threads, an issue and a document with 10,000 comments) by SQL,
                   then one personal agent token for each of person-0 to person-6 through Dispatch;
                   writes tokens.json (mode 600)
  seed-issue-lists the issue list's corpus of dispatch://INFRA-7548 (issuelistseed.Seed, Production: 17,502
                   issues in 25 projects, the largest of 7,558; -profile tenfold, ten times the data:
                   163,710 issues, the largest project of 75,580; with -issues n, ProductionAt(n): those
                   projects scaled to n) by SQL; writes issue-list-corpus.json and prints the counts it
                   reads back
  seed-tokens      one personal agent token for each of person-0 to person-6 through Dispatch, the
                   token half of seed-lists; writes tokens.json (mode 600)
  probe            one write of each kind of a step's write mix and one read with each identity, on
                   the clone the step measures (run-step.sh --probe); exit 1 on a write or read that
                   was not answered 2xx, or a marked write with no commit row
  roster-front     the front of the stack's listener that pads GET /v1/sessions with synthetic
                   sessions up to -pad and passes every other request through
  accesslog        each route's offered and completed counts, p50, p95 and p99 of its lines' judged
                   time (first_byte_ms where a line carries one, else elapsed_ms), the count of 1 s
                   or more and the 5xx count (status 500 or more, or aborted=true) from Dispatch's
                   access log, or under -issue-list or a mix of its forms the issue list's report;
                   -judge holds each to the read limits and exits 1 on a route that fails
  issue-list-forms each scheduled form with nested value paths over the issue-list corpus;
                   -concrete-values lists each value path separately for counts and EXPLAIN
  issue-list-totals
                   c-v2-tenfold's totals after the window: each page's total beside its form's
                   count by SQL, each form's verdict into -json and their table on stdout
  continuation-cost
                   the continued /api/v2 issue lists of dispatch://INFRA-7641 timed as one caller, one
                   request at a time, against a Dispatch on loopback, and what the server's own
                   executions read of the continuation tables; writes summary.json and report.md as
                   each phase ends and runs continuation-judge; exit 1 on a failed verdict
  continuation-judge
                   a file of access lines grouped by the cost run's forms or by production's
                   continuation field and held to the read limits, with the cost run's growth
                   verdict; exit 1 on a failed verdict
  continuation-writes
                   the write cost of issue_list_times's triggers: 1,000 writes of each of five kinds
                   against a Dispatch on loopback, without the triggers, with them and without them
                   again, each kind's latency and WAL by relation reported in summary.json and
                   report.md, judged by nothing; exit 1 only where the harness could not run it
  heap-only-kinds  c-heap-only's kinds phase of dispatch://INFRA-7548 (job/issue-list-run.sh): each
                   kind of write alone against a Dispatch on loopback at rest, between readings of
                   its WAL and row counts, into the files the script's kinds_summary reads
  refs-shape       check the references answers of the LGA issues against production's shape
  refs-fetch       write a TSV of every seeded issue's references answer (status, ETag, sha256, bytes)
  run              one load step against the stack in stack.json; writes summary.json and profiles
  loop-seed-plan   plan the Verified Linux spec loop's own seed, without a stack; writes loopseed.plan.json
  loop-seed-write  write that plan to a Dispatch through its API, resumably
                   (public.loadtest_loop_ids maps each planned object to the one it created);
                   writes loopseed.meta.json
  loop-seed-check  compare a written loop seed with its plan over Postgres; exit 1 on a failed line
  loop-seed-export read public.loadtest_loop_ids and that plan into loopseed.seed.json: the ids, quote rows
                   and search terms a run needs to drive the loop (run -loop-seed)
  plan-docs        print, without a stack, the documents a step's in-window edits and uploads write
                   the most versions to (the run's own plan of the same flags, seed.json)
  tables           render TABLES.md and pprof tops from step directories
  seed-finish      after seed: wait for the outbox, the block-index backfill and, with -url, for
                   meaning search to embed the seed; vacuum, install the commit-time trigger
  stub-embed       serve Azure's embeddings route over https with a certificate it generates
                   (-cert-out, for Dispatch's SSL_CERT_FILE): deterministic 1536-float vectors,
                   so a deployment with no Azure still embeds what the seed writes
  oidc-mint        generate a P-256 key and one ES256 token of it per -sub, each written to its own
                   file, for a cluster copy's own token issuer (cluster.sh up); prints the key's
                   public half as JSON
  cgroup-merge     reduce a cluster sampler's cgroup.jsonl to a step directory's cgroup.json
  vm-sample        sample the VMs' containers and the VMs themselves over ssh (vm/sample.sh) into
                   a cgroup.jsonl, the file cgroup-merge reads
  cloudsql-cpu     a Cloud SQL instance's CPU over a step's window, from Cloud Monitoring; writes
                   the step's cloudsql-cpu.json
  pg-statements    reset pg_stat_statements at a step's start, sample the lock waits of pg_locks
                   over it, and write the step's pg-statements.json when the step ends (SIGTERM)
  pg-size          the database's size into the step's pg-size.json: -phase start, then -phase end
  curves           CURVES.md, curves.csv, KNEES.md, refine.txt and TREND.md from cluster step directories
  step-check       one step directory judged against acceptance A3 of dispatch://INFRA-988: every
                   offered rate of R5 and the unit sessions within 5% of the step's own targets,
                   no proposal past 30 unit sessions at once, every measurement of R6 present and
                   a pass or a fail for each criterion of R8; exit 1 on a failed clause
  server-latency   the server's time per route from a step's dispatch.log request lines (count,
                   p50, p95, p99, max, 5xx, mean db_ms) and a verdict per route; exit 1 on a fail
  codepaths        CODEPATHS.md and codepaths.json: a replay step's CPU and memory by code path beside the outage
  backlog          publish envelopes to the sessions' agent subjects (restart-step.sh); writes a JSON summary
  restart-report   the backlog and duplicate report of one restart run (restart-step.sh)
  series-sessions  print the session count of the series step at a load factor
  open-docs-day    a production day's document-socket lines (Cloud Logging) and pod memory (Cloud
                   Monitoring) as series.json and peak.json, and with -dispatch-url the reading file
  open-docs        hold a whole-number multiple of the reading file's documents open on a Dispatch,
                   each of its row's size with its row's sockets, typing, for a warm-up and a
                   measured time; writes open-docs.json
  open-docs-series one run of open-docs as series.json: each 15 s, each Dispatch process's working set
                   and memory.max (cgroup.jsonl), and the documents open by the run's access lines,
                   every one and the drive's own; checks each socket of open-docs.json has its line
  open-docs-judge  judge one series.json, a run's or a day's, and exit 1 naming each miss: a Dispatch
                   process that ended, a limit or a reading missing, a working set at 80% of its
                   limit, a drive socket with no line, documents below 95% of the target; with -out
                   writes judge.txt and open-docs-judge.json
  trigger-sql      print the commit-time trigger SQL (commit-trigger.sql)
  box-busy         print the box's busy fraction over the next 5 s, from /proc/stat
  replay-fetch     read a project's state at -at and its writes to -until from a Dispatch, read-only;
                   writes a replay bundle (DISPATCH_URL, DISPATCH_TOKEN_FILE)
  replay-pack      pack a replay bundle as deterministic zstd tar parts
  replay-unpack    unpack replay-pack's parts into a directory
  replay-verify-bundle
                   check every file of a bundle against bundle.meta.json's sha256; print counts
  replay-seed      recreate a replay bundle's state on the stack through Dispatch's API, resumably
                   (public.loadtest_replay_ids maps each logged id to the local one)
  replay-check-seed
                   compare a replay seed's documents with the bundle; exit 1 on a difference
  replay-checksum  print row counts and an md5 of every version's markdown and comment body
  replay-logical-dump
                   write a replay seed's documents and comments with every uuid and timestamp masked
  replay-plan      print, without a stack, the actions and requests a replay run would send (run's
                   -replay-* flags and -rng-seed), as JSON counts

Run "loadgen <command> -h" for a command's flags.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "proxy":
		err = runProxy(os.Args[2:])
	case "seed":
		err = runSeed(os.Args[2:])
	case "seed-refs":
		err = runSeedRefs(os.Args[2:])
	case "seed-polls":
		err = runSeedPolls(os.Args[2:])
	case "seed-lists":
		err = runSeedLists(os.Args[2:])
	case "seed-issue-lists":
		err = runSeedIssueLists(os.Args[2:])
	case "seed-tokens":
		err = runSeedTokens(os.Args[2:])
	case "probe":
		err = runProbe(os.Args[2:])
	case "roster-front":
		err = runRosterFront(os.Args[2:])
	case "accesslog":
		err = runAccessLog(os.Args[2:])
	case "issue-list-forms":
		err = runIssueListForms(os.Args[2:])
	case "issue-list-totals":
		err = runIssueListTotals(os.Args[2:])
	case "continuation-cost":
		err = runContinuationCost(os.Args[2:])
	case "continuation-writes":
		err = runContinuationWrites(os.Args[2:])
	case "heap-only-kinds":
		err = runHeapOnlyKinds(os.Args[2:])
	case "continuation-judge":
		err = runContinuationJudge(os.Args[2:])
	case "refs-shape":
		err = runRefsShape(os.Args[2:])
	case "refs-fetch":
		err = runRefsFetch(os.Args[2:])
	case "run":
		err = runLoad(os.Args[2:])
	case "loop-seed-plan":
		err = runLoopSeedPlan(os.Args[2:])
	case "loop-seed-write":
		err = runLoopSeedWrite(os.Args[2:])
	case "loop-seed-check":
		err = runLoopSeedCheck(os.Args[2:])
	case "loop-seed-export":
		err = runLoopSeedExport(os.Args[2:])
	case "plan-docs":
		err = runPlanDocs(os.Args[2:])
	case "tables":
		err = runTables(os.Args[2:])
	case "seed-finish":
		err = runSeedFinish(os.Args[2:])
	case "stub-embed":
		err = runStubEmbed(os.Args[2:])
	case "oidc-mint":
		err = runOIDCMint(os.Args[2:])
	case "cgroup-merge":
		err = runCgroupMerge(os.Args[2:])
	case "vm-sample":
		err = runVMSample(os.Args[2:])
	case "cloudsql-cpu":
		err = runCloudSQLCPU(os.Args[2:])
	case "pg-statements":
		err = runPGStatements(os.Args[2:])
	case "pg-size":
		err = runPGSize(os.Args[2:])
	case "curves":
		err = runCurves(os.Args[2:])
	case "step-check":
		err = runStepCheck(os.Args[2:])
	case "server-latency":
		err = runServerLatency(os.Args[2:])
	case "codepaths":
		err = runCodepaths(os.Args[2:])
	case "backlog":
		err = runBacklog(os.Args[2:])
	case "restart-report":
		err = runRestartReport(os.Args[2:])
	case "series-sessions":
		err = runSeriesSessions(os.Args[2:])
	case "open-docs-day":
		err = openDocsDayRun(os.Args[2:])
	case "open-docs":
		err = openDocsDriveRun(os.Args[2:])
	case "open-docs-series":
		err = openDocsSeriesRun(os.Args[2:])
	case "open-docs-judge":
		err = openDocsJudgeRun(os.Args[2:])
	case "replay-fetch":
		err = runReplayFetch(os.Args[2:])
	case "replay-pack":
		err = runReplayPack(os.Args[2:])
	case "replay-unpack":
		err = runReplayUnpack(os.Args[2:])
	case "replay-verify-bundle":
		err = runReplayVerifyBundle(os.Args[2:])
	case "replay-seed":
		err = runReplaySeed(os.Args[2:])
	case "replay-check-seed":
		err = runReplayCheckSeed(os.Args[2:])
	case "replay-checksum":
		err = runReplayChecksum(os.Args[2:])
	case "replay-logical-dump":
		err = runReplayLogicalDump(os.Args[2:])
	case "replay-plan":
		err = runReplayPlan(os.Args[2:])
	case "trigger-sql":
		fmt.Print(commitTriggerSQL)
	case "box-busy":
		busy, ok := boxBusy(context.Background(), boxBusyBeforeWindow)
		if !ok {
			err = fmt.Errorf("/proc/stat gave no ticks")
		} else {
			fmt.Printf("%.4f\n", busy)
		}
	default:
		fmt.Fprintf(os.Stderr, "loadgen: unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "loadgen %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}

// loadtestRoot is where the stack keeps all its state: $LOADTEST_ROOT, or
// ${TMPDIR:-/tmp}/dispatch-loadtest as stack.sh defaults it.
func loadtestRoot() string {
	if root := os.Getenv("LOADTEST_ROOT"); root != "" {
		return root
	}
	return filepath.Join(os.TempDir(), "dispatch-loadtest")
}

// seriesSessions is the session count of the series step at load factor f: piecewise linear
// through the spec's three points (100 at 0.25x, 400 at 1x, 1,000 at 10x), 400·f up to 1x and
// 400 + 600·(f−1)/9 above it.
func seriesSessions(f float64) int {
	if f <= 1 {
		return int(math.Round(400 * f))
	}
	return int(math.Round(400 + 600*(f-1)/9))
}

func runSeriesSessions(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: loadgen series-sessions <factor>")
	}
	f, err := strconv.ParseFloat(args[0], 64)
	if err != nil || !finite(f) || f <= 0 {
		return fmt.Errorf("factor %q is not a positive number", args[0])
	}
	fmt.Println(seriesSessions(f))
	return nil
}
