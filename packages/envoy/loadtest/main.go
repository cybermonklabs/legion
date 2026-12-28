package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"

	"github.com/sjawhar/envoy/loadtest/envoyload"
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
                   163,710 issues, the largest project of 75,580) by SQL; writes issue-list-corpus.json
                   and prints the counts it reads back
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
  seed-finish      after seed: wait for the outbox, the block-index backfill, the boot fills that
                   -boot-fills names and, with -url, for meaning search to embed the seed; vacuum,
                   install the commit-time trigger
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
  route-cost       the server time of seven reads (four required, the comment list, two GET-IF) over
                   a step's window, from its dispatch.log access lines: each one's count, 304 count,
                   other non-2xx count and elapsed_ms p95; writes route-cost.json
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
  envoy-capture    scrub -in <raw dir> -out <new dir> -rules <file>: copy a spike Job's raw captures
                   with each private host, bucket, domain and identity the rules file declares
                   replaced by one placeholder everywhere and every credential removed; refuses,
                   writing nothing, a file it cannot clean (envoyload/capture_scrub.go)
  envoy-profiles   show -version <v> [-scale <1|10|fanout|topics>], or compare -version <v>
                   -traffic <file> [-profiles <path>]: resolve or compare the versioned load profiles
  envoy-job        render -run <run file> -results-folder <folder> -bucket <bucket> -label-domain <domain>
                   -harness-commit <commit> -compute-class <class> -storage-class <class> ...
                   -out <file>: fill the harness Job of a run file, refusing an unset private input;
                   prints the run id (envoyload/job.go)
  envoy-run        -run <run file> [-dry-run] [-observers <a,b>] ...: the driver of one attempt of a run
                   in its Job: check the run file, write started.json, prepare the observers, fetch or
                   build each program, run the executor and write the one end record; -dry-run prints
                   the run as the driver applies it (envoyload/run.go)
  envoy-node       -name <server> -config <nats.conf> -control-dir <dir>: run one NATS server of the
                   harness Job's cluster and answer the driver's control requests (envoyload/node.go)
  envoy-corpus     -out <dir> [-name <name>] [-github-dir <dir>] [-slack-dir <dir>]:
                   build a byte-for-byte corpus from the committed GitHub and Slack fixtures; or
                   reduce -in <generator corpus> -out <new dir> -max-body-bytes <n>: verify a corpus
                   webhook-corpus wrote, then copy of each route, event and action its delivery with
                   the smallest body of at most n bytes into a corpus of the same form; -out may hold
                   one README.md, which stays; prints the new manifest.json's SHA-256 last
                   (envoyload/corpus_generator.go)
  envoy-stage      bundle -bucket <bucket> -results-folder <folder> -run <run id> -commit <commit>,
                   or corpus -dir <dir> -bucket <bucket> -results-folder <folder> -name <name>:
                   verify and stage a run input, written once; a corpus only where the repository
                   commits it (envoyload/stage.go)
  envoy-judge      -check <check id> (-record <results.json> | -bucket <bucket> -results-folder <folder>
                   -run <run id> -job-record <job.json>) [-copy <kind>] [-merge-commit <commit>]
                   [-copy-of <results.json>] [-json]: judge each clause of a check from a run's end
                   record, read once the saved manager Job record shows the Job ended; h-v-production
                   needs -merge-commit; exit 1 unless the check passed (envoyload/judge.go)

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
		err = runPlanDocs(os.Args[2:], os.Stdout)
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
	case "route-cost":
		err = runRouteCost(os.Args[2:])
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
	case "envoy-capture":
		err = envoyload.Capture(os.Args[2:], os.Stdout)
	case "envoy-profiles":
		err = envoyload.RunProfilesCommand(os.Args[2:])
	case "envoy-job":
		err = envoyload.RunJobCommand(os.Args[2:])
	case "envoy-run":
		err = envoyload.RunCommand(os.Args[2:])
	case "envoy-node":
		err = envoyload.RunNodeCommand(os.Args[2:])
	case "envoy-corpus":
		err = envoyload.RunCorpusCommand(os.Args[2:])
	case "envoy-stage":
		err = envoyload.RunStageCommand(os.Args[2:])
	case "envoy-judge":
		err = envoyload.RunJudgeCommand(os.Args[2:])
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

func loadtestRoot() string {
	if root := os.Getenv("LOADTEST_ROOT"); root != "" {
		return root
	}
	return filepath.Join(os.TempDir(), "dispatch-loadtest")
}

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
