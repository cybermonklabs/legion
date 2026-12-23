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

	"github.com/sjawhar/envoy/loadtest/envoyload"
)

const usage = `usage: loadgen <command> [flags]

commands:
  proxy            TCP latency proxy (toward Postgres, or toward the listener for --envoy-rtt)
  seed             seed 4 projects, 1,000 issues and 8,000 comments through Dispatch; writes seed.json
  seed-refs        add production-shaped dispatch:// references to that seed: 1,000 cited documents
  seed-polls       add the polls run's fixtures to that seed (question blocks, copies, reply chains,
                   asks, messages, session answer windows) through Dispatch; writes polls-seed.json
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
  envoy-capture    scrub -in <raw dir> -out <new dir> -rules <file>: copy a spike Job's raw captures
                   with each private host, bucket, domain and identity the rules file declares
                   replaced by one placeholder everywhere and every credential removed; refuses,
                   writing nothing, a file it cannot clean (envoyload/capture_scrub.go)
  envoy-broker-standin
                   -config <identities.json> -bearer-file <file> [-addr 127.0.0.1:0]: answer the
                   listener's POST /v1/oauth/introspect, and an edge's GET /v1/project-repositories,
                   for each identity of a run as the secrets broker answers it; prints the address
                   it serves on (envoyload/brokerstandin.go)
  envoy-profiles   show -version <v> [-scale <1|10|fanout|topics>], or compare -version <v>
                   -traffic <file> [-profiles <path>]: resolve or compare the versioned load profiles;
                   or from-queries -day <YYYY-MM-DD> -query-commit <commit> -stored <file>
                   -recipients <file> -fanout-bytes <file> -day-flags <file> [-absent <file>
                   -absent-query <path>] -out <file>: write a measured version's axes from one
                   day's query answers, refusing a day flagged native
  envoy-job        render -run <run file> -results-folder <folder> -bucket <bucket> -label-domain <domain>
                   -harness-commit <commit> ... -out <file>: fill the harness Job of a run file, a
                   native run's one pod of every container among them, refusing an unset private
                   input; prints the run id; or launch -manifest <file>: submit a native run's Job
                   and record its admission and Ready times in the run's cluster folder
                   (envoyload/job.go)
  envoy-run        -run <run file> [-dry-run] [-observers <a,b>] ...: the driver of one attempt of a run
                   in its Job: check the run file, write started.json, prepare the observers, fetch or
                   build each program, run the executor and write the one end record; -dry-run prints
                   the run as the driver applies it (envoyload/run.go)
  envoy-node       -name <server> -config <nats.conf> -control-dir <dir> ...: run one NATS server
                   of the harness's cluster and answer the driver's control requests through a
                   control directory (envoyload/node.go)
  envoy-replica    -name <replica> -program <binary> -control-dir <dir> -log <file>: supervise one
                   replica of a native run in its own container, start its program on the driver's
                   request behind a delay proxy to each NATS server, and answer the driver's control
                   requests (envoyload/node.go)
  envoy-proxies    -name <container> -control-dir <dir> -proxy-file <file> ...: run a native run's
                   route delay proxies, each -proxy-file's, in their own container, outside every
                   NATS container's limits, and answer the driver's control requests
                   (envoyload/node.go)
  envoy-corpus     -out <dir> [-name <name>] [-github-dir <dir>] [-slack-dir <dir>]:
                   build a byte-for-byte corpus from the committed GitHub and Slack fixtures; or
                   reduce -in <generator corpus> -out <new dir> -max-body-bytes <n>: verify a corpus
                   webhook-corpus wrote, then copy of each route, event and action its delivery with
                   the smallest body of at most n bytes into a corpus of the same form; -out may hold
                   one README.md, which stays; prints the new manifest.json's SHA-256 last
                   (envoyload/corpus_generator.go)
  envoy-stage      bundle -bucket <bucket> -results-folder <folder> -run <run id> -commit <commit>,
                   or corpus -dir <dir> -bucket <bucket> -results-folder <folder> -name <name>:
                   verify and stage a run input, written once (envoyload/stage.go)
  envoy-judge      -check <check id> (-record <results.json> | -bucket <bucket> -results-folder <folder>
                   -run <run id> -job-record <job.json>) [-copy <kind>] [-json]: judge each clause of a
                   check from a run's end record, read once the saved manager Job record shows the Job
                   ended; exit 1 unless the check passed (envoyload/judge.go)
                   or fanout-table <results.json>... | fanout-table -make-record <scan|router> |
                   fanout-table -select <verdicts.json>: the fan-out benchmark's results table, raw
                   values with no mark, and an arm's partition count (envoyload/fanout_table.go)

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
	case "envoy-capture":
		err = envoyload.Capture(os.Args[2:], os.Stdout)
	case "envoy-broker-standin":
		err = envoyload.RunBrokerStandInCommand(os.Args[2:])
	case "envoy-profiles":
		err = envoyload.RunProfilesCommand(os.Args[2:])
	case "envoy-job":
		err = envoyload.RunJobCommand(os.Args[2:])
	case "envoy-run":
		err = envoyload.RunCommand(os.Args[2:])
	case "envoy-node":
		err = envoyload.RunNodeCommand(os.Args[2:])
	case "envoy-replica":
		err = envoyload.RunReplicaCommand(os.Args[2:])
	case "envoy-proxies":
		err = envoyload.RunProxiesCommand(os.Args[2:])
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
