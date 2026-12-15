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
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const usage = `usage: loadgen <command> [flags]

commands:
  proxy            TCP latency proxy (toward Postgres, or toward the listener for --envoy-rtt)
  copy             copy a point-in-time clone's data in place at -multiple, replacing -private-projects'
                   text, and (with -probe-projects, -rank) add the probe projects and rank the largest
                   issues; writes copy.json (-target cloudsql|incluster, -dsn-file, -instance, -out)
  mix-fetch        read the day from -from to -to from the request-log view as this process's Google
                   identity and write the mix document mix-<day>.json and MIX-<day>.md
                   (-view, -project, -sessions-query, -prometheus-api)
  mix-redact       reduce a captured page of request lines to one -entry, or with -answer a captured
                   HTTP answer, and redact it to a fixture (-in, -out)
  route-census     for each mounted workload route, read whether the request-log view held a line of it
                   over -days and write ROUTE-CENSUS-<date>.md with the mix's requests a day
                   (-view, -mix, -out)
  seed             seed 4 projects, 1,000 issues and 8,000 comments through Dispatch; writes seed.json
  seed-refs        add production-shaped dispatch:// references to that seed: 1,000 cited documents
  seed-polls       add the polls run's fixtures to that seed (question blocks, copies, reply chains,
                   asks, messages, session answer windows) through Dispatch; writes polls-seed.json
  refs-shape       check the references answers of the LGA issues against production's shape
  refs-fetch       write a TSV of every seeded issue's references answer (status, ETag, sha256, bytes)
  run              one load step against the stack in stack.json; writes summary.json and profiles
                   (-source mix replays a saved mix of loadgen mix-fetch on the copy of loadgen copy:
                   -mix, -copy, -rate-multiple, -session-multiple, -mix-hour, -mix-change, -mix-only;
                   -probe one|both runs Part E's access probe of the window and writes probe.json)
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
                   the step's cloudsql-cpu.json, with the p95 and highest of its 1-minute means
  github-fake      the load stack's GitHub: answer each call the server makes after the latency sample's
                   time (-latency sample) or at once (-latency 0), with one installation for each owner
                   of -repos, and serve its counts at /_githubfake/counts; runs until SIGTERM (-listen)
  pr-heads         write the copy's pull request heads at its multiple, each replica issue's as its clone
                   issue holds them at the shas the GitHub fake answers, and list every head with its check
                   runs in seeded-heads.json (-pg-file, -copy, -out)
  ci-revisions-seed
                   fill the copy's copy of intake's CI record for every head of seeded-heads.json through
                   Dispatch's own reader, and read back a sample of the heads' results from the copy
                   (-nats, -heads, -dispatch, -token-file, -replicas, -max-bytes, -wait, -out)
  scrape-processes resolve the Dispatch pods' headless Service each interval and scrape each one's
                   /metrics; on SIGTERM write the step's envoy-processes.jsonl; runs in the Job
  fleet-peers      read the copy's public.server_processes and write one fleet.json entry per Dispatch
                   process (build, schema, owner-lock protocol, file store, embedder, heartbeats, image
                   digest from -images); runs in the Job before judge-input
  judge-input      assemble a step's files (per-process scrapes and final metrics logs, summary.json,
                   the mix, pg-statements.json, restarts, probe lines, effects.json) into judge-input.json; runs in the Job
  job-files        write named step files to stdout as framed lines Cloud Logging keeps whole
                   (loadtest-file <run> <name> begin/<i>/<n>/end); runs in the Job
  job-files-fetch  read a Job pod's framed file lines back from Cloud Logging and reassemble each file,
                   refusing a file with a missing chunk, a wrong byte count or a wrong sha256; runs in the issue pod
  judge            read a run's four series from each Dispatch process, the scratch copy's CPU and the
                   probe report, and write report.json and REPORT.md; exit 0 pass, 1 fail, 2 unmeasured
                   (-job reads the Job's files from its log and the scratch copy's CPU, the run's second step)
  effects          judge a run's six effects from the step's effects.json (no lost or doubled write,
                   dense issue numbers, no cross-project cycle, every owed frame in owner order)
  prod-latency     a route family's p95 from production's latency histogram (Managed Prometheus) and
                   from the same hour's request lines (the request-log view), side by side, for c-metrics
  pg-statements    read every row of pg_stat_statements at the step's start, sample the lock waits of
                   pg_locks over it, and on SIGTERM read every row again and write the ranked increases
                   and those waits as the step's pg-statements.json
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
                   -replay-* flags and -rng-seed), as JSON counts; with -source mix, the requests,
                   sessions, polls and sockets a mix run would send over -duration (run's mix flags)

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
	case "copy":
		err = runCopy(os.Args[2:])
	case "mix-fetch":
		err = runMixFetch(os.Args[2:])
	case "mix-redact":
		err = runMixRedact(os.Args[2:])
	case "route-census":
		err = runRouteCensus(os.Args[2:])
	case "seed":
		err = runSeed(os.Args[2:])
	case "seed-refs":
		err = runSeedRefs(os.Args[2:])
	case "seed-polls":
		err = runSeedPolls(os.Args[2:])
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
	case "github-fake":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err = githubfake.Run(ctx, os.Args[2:], os.Stderr)
		stop()
	case "pr-heads":
		err = runPRHeads(os.Args[2:])
	case "ci-revisions-seed":
		err = runCIRevisionsSeed(os.Args[2:])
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
	case "scrape-processes":
		err = runScrapeProcesses(os.Args[2:])
	case "fleet-peers":
		err = runFleetPeers(os.Args[2:])
	case "judge-input":
		err = runJudgeInput(os.Args[2:])
	case "job-files":
		err = runJobFiles(os.Args[2:])
	case "job-files-fetch":
		err = runJobFilesFetch(os.Args[2:])
	case "judge":
		err = runJudge(os.Args[2:])
	case "effects":
		err = runEffects(os.Args[2:])
	case "prod-latency":
		err = runProdLatency(os.Args[2:])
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
		err = runReplayPlanCommand(os.Args[2:])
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
