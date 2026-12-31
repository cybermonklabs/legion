package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type loadgenCommand struct {
	name        string
	synopsis    string
	description string
	detail      string
	run         func(args []string) error
}

var loadgenCommands []loadgenCommand

func init() {
	loadgenCommands = []loadgenCommand{
		{
			name:        "proxy",
			synopsis:    "[flags]",
			description: "TCP latency proxy (toward Postgres, or toward the listener for --envoy-rtt)",
			run:         runProxy,
		},
		{
			name:        "seed",
			synopsis:    "[flags]",
			description: "seed 4 projects, 1,000 issues and 8,000 comments through Dispatch; writes seed.json",
			run:         runSeed,
		},
		{
			name:        "seed-refs",
			synopsis:    "[flags]",
			description: "add production-shaped dispatch:// references to that seed: 1,000 cited documents",
			run:         runSeedRefs,
		},
		{
			name:     "seed-asks",
			synopsis: "(-census FILE [-plan-only [-require-references]] | -verify) [flags]",
			description: "add census-sized asks, threads and inbound references to that seed, or verify\n" +
				"them through Dispatch's reads; writes seed-ask-ids.json and seed-readers.txt",
			detail: seedAsksHelp,
			run:    runSeedAsks,
		},
		{
			name:     "seed-polls",
			synopsis: "[flags]",
			description: "add the polls run's fixtures to that seed (question blocks, copies, reply chains,\n" +
				"asks, messages, session answer windows) through Dispatch; writes polls-seed.json",
			run: runSeedPolls,
		},
		{
			name:     "seed-lists",
			synopsis: "[flags]",
			description: "the list seed of dispatch://INFRA-7293 (listseed.Seed: 22,890 roster sessions, people\n" +
				"with 10,000 marks and threads, an issue and a document with 10,000 comments) by SQL,\n" +
				"then one personal agent token for each of person-0 to person-6 through Dispatch;\n" +
				"writes tokens.json (mode 600)",
			run: runSeedLists,
		},
		{
			name:     "seed-issue-lists",
			synopsis: "[flags]",
			description: "the issue list's corpus of dispatch://INFRA-7548 (issuelistseed.Seed, Production: 17,502\n" +
				"issues in 25 projects, the largest of 7,558; -profile tenfold, ten times the data:\n" +
				"163,710 issues, the largest project of 75,580; with -issues n, ProductionAt(n): those\n" +
				"projects scaled to n) by SQL; writes issue-list-corpus.json and prints the counts it\n" +
				"reads back",
			detail: seedIssueListsHelp,
			run:    runSeedIssueLists,
		},
		{
			name:     "seed-tokens",
			synopsis: "[flags]",
			description: "one personal agent token for each of person-0 to person-6 through Dispatch, the\n" +
				"token half of seed-lists; writes tokens.json (mode 600)",
			run: runSeedTokens,
		},
		{
			name:     "probe",
			synopsis: "[flags]",
			description: "one write of each kind of a step's write mix and one read with each identity, on\n" +
				"the clone the step measures (run-step.sh --probe); exit 1 on a write or read that\n" +
				"was not answered 2xx, or a marked write with no commit row",
			run: runProbe,
		},
		{
			name:     "roster-front",
			synopsis: "[flags]",
			description: "the front of the stack's listener that pads GET /v1/sessions with synthetic\n" +
				"sessions up to -pad, each with a heartbeat every 90 s, and passes every other\n" +
				"request through",
			run: runRosterFront,
		},
		{
			name:     "accesslog",
			synopsis: "[flags]",
			description: "each route's offered and completed counts, p50, p95 and p99 of its lines' judged\n" +
				"time (first_byte_ms where present, else elapsed_ms, with GET /api/v1/projects/{key}/artifacts\n" +
				"always using elapsed_ms), the count of 1 s or more and the 5xx\n" +
				"count (status 500 or more, or aborted=true) from Dispatch's\n" +
				"access log, or under -issue-list or a mix of its forms the issue list's report;\n" +
				"-judge holds each to the read limits and exits 1 on a route that fails",
			run: runAccessLog,
		},
		{
			name:     "issue-list-forms",
			synopsis: "[flags]",
			description: "each scheduled form with nested value paths over the issue-list corpus;\n" +
				"-concrete-values lists each value path separately for counts and EXPLAIN",
			run: runIssueListForms,
		},
		{
			name:     "issue-list-totals",
			synopsis: "[flags]",
			description: "c-v2-tenfold's totals after the window: each page's total beside its form's\n" +
				"count by SQL, each form's verdict into -json and their table on stdout",
			run: runIssueListTotals,
		},
		{
			name:     "continuation-cost",
			synopsis: continuationCostSynopsis,
			description: "the continued /api/v2 issue lists timed as one caller, one request at a time,\n" +
				"against a Dispatch on loopback, and what the server's own executions read of the\n" +
				"continuation tables; writes summary.json and report.md as each phase ends and\n" +
				"judges the run; exit 1 on a failed verdict",
			detail: continuationCostHelp,
			run:    runContinuationCost,
		},
		{
			name:     "ask-comparison",
			synopsis: askComparisonSynopsis,
			description: "what comparing a new question with the answered ones costs: block asks questions of\n" +
				"one Dispatch on loopback at a steady rate, comparing each first at the head, and\n" +
				"writes their times; report puts the blocks of each build together and judges them",
			detail: askComparisonHelp,
			run:    runAskComparisonCommand,
		},
		{
			name:        "refs-shape",
			synopsis:    "[flags]",
			description: "check the references answers of the LGA issues against production's shape",
			run:         runRefsShape,
		},
		{
			name:        "refs-fetch",
			synopsis:    "[flags]",
			description: "write a TSV of every seeded issue's references answer (status, ETag, sha256, bytes)",
			run:         runRefsFetch,
		},
		{
			name:        "refs-census",
			synopsis:    refsCensusSynopsis,
			description: "measure ordinary and largest inbound references through Dispatch's API",
			detail:      refsCensusHelp,
			run:         runRefsCensus,
		},
		{
			name: "read-limits-verdict",
			synopsis: "-summary FILE -latency FILE -mix FILE -readers FILE -routes-v1 FILE -routes-v2 FILE " +
				"[-subscribers judged|reported]",
			description: "check delivered request counts and server latency against the read limits",
			detail:      readLimitsVerdictHelp,
			run:         func(args []string) error { return runReadLimitsVerdict(args, os.Stdout, os.Stderr) },
		},
		{
			name:        "run",
			synopsis:    "[flags]",
			description: "one load step against the stack in stack.json; writes summary.json and profiles",
			run:         runLoad,
		},
		{
			name:        "loop-seed-plan",
			synopsis:    "[flags]",
			description: "plan the Verified Linux spec loop's own seed, without a stack; writes loopseed.plan.json",
			run:         runLoopSeedPlan,
		},
		{
			name:     "loop-seed-write",
			synopsis: "[flags]",
			description: "write that plan to a Dispatch through its API, resumably\n" +
				"(public.loadtest_loop_ids maps each planned object to the one it created);\n" +
				"writes loopseed.meta.json",
			run: runLoopSeedWrite,
		},
		{
			name:        "loop-seed-check",
			synopsis:    "[flags]",
			description: "compare a written loop seed with its plan over Postgres; exit 1 on a failed line",
			run:         runLoopSeedCheck,
		},
		{
			name:     "loop-seed-export",
			synopsis: "[flags]",
			description: "read public.loadtest_loop_ids and that plan into loopseed.seed.json: the ids, quote rows\n" +
				"and search terms a run needs to drive the loop (run -loop-seed)",
			run: runLoopSeedExport,
		},
		{
			name:     "plan-docs",
			synopsis: "[flags]",
			description: "print, without a stack, the documents a step's in-window edits and uploads write\n" +
				"the most versions to (the run's own plan of the same flags, seed.json)",
			run: func(args []string) error { return runPlanDocs(args, os.Stdout) },
		},
		{
			name:        "tables",
			synopsis:    "[-out TABLES.md] [-bin envoy-dispatch] [-tops=false] <step dir>...",
			description: "render TABLES.md and pprof tops from step directories",
			detail:      tablesColumnsHelp,
			run:         runTables,
		},
		{
			name:     "seed-finish",
			synopsis: "(-pg <postgres url> | -pg-file <path>) [-timeout 15m] [-url <dispatch url> -token-file <path> [-embed-timeout 8h] [-embed-progress <path>]]",
			description: "after seed: wait for the outbox, the block-index backfill, the search windows\n" +
				"and, with -url, for meaning search to embed the seed; delete every row of\n" +
				"request_keys (all idempotency keys); vacuum, install the commit-time trigger",
			run: runSeedFinish,
		},
		{
			name:     "stub-embed",
			synopsis: "-key-file <path> [-listen 127.0.0.1:8443] [-cert-out <pem>] [-host <name or ip>]... [-throttle-every 0] [-query-delays <file> [-query-delay-draw " + stubEmbedDrawEachCall + "] [-delay-documents]]",
			description: "serve Azure's embeddings route over https with a certificate it generates\n" +
				"(-cert-out, for Dispatch's SSL_CERT_FILE): deterministic 1536-float vectors,\n" +
				"so a deployment with no Azure still embeds what the seed writes",
			detail: "Serves Azure's embeddings route over https with a certificate it generates: point Dispatch's\n" +
				"DISPATCH_AZURE_EMBED_ENDPOINT at it and its SSL_CERT_FILE at -cert-out, so Dispatch trusts it.\n" +
				"Each request's log line names the deployment that it asked for, as model \"<name>\".\n" +
				"\n" +
				"Query delays: the file of -query-delays holds the embed_us of production's searches in the window\n" +
				"that you replay. Read every page of GET /api/v2/search-records (at most 500 records a page) and\n" +
				"leave out each null, as jq -r '.items[].embed_us // empty' does. Blank lines do not count.\n" +
				"Only a query call that gets vectors waits, until its time has passed or its caller gives up. Its\n" +
				"log line ends in the time drawn: query role first (or second), query delay <n>us. A batch, and a\n" +
				"call that the stub refuses, are answered at once.\n" +
				"\n" +
				"Dispatch sends two calls for each search at once and takes the first answer. A query call is the\n" +
				"second when a first call of the same text still waits and has had no second. Every other query\n" +
				"call is a first. So the first calls less the second calls are those that found no partner.\n" +
				"A comparison of two runs has four limits:\n" +
				"  Searches of one text that overlap: the stub can pair calls of different searches. Where Dispatch\n" +
				"  sends one call for each search, it takes the second of two overlapping searches for a second call.\n" +
				"  A late second call: one that comes after its first was answered counts as a first. It takes the\n" +
				"  first call's time again in the two by-text modes, and a new random one in the others.\n" +
				"  A call that -throttle-every refuses: it has no role, so its partner counts as one with none.\n" +
				"  Which call is first: the one that arrives first, whichever deployment it asks for. So the two\n" +
				"  times of a text can change places between runs. The shorter of them stays the same.\n" +
				"\n" +
				"To compute the time of the two by-text modes in another program: n is the number of times in the\n" +
				"file, counted from 0, and D is the SHA-256 of the text's UTF-8 bytes. The first call takes time\n" +
				"D[0:8] mod n. In by-text-second-apart the second call takes time D[8:16] mod n. Each eight bytes\n" +
				"are one big-endian integer. For the text abc and 7 times, these are times 2 and 0.",
			run: runStubEmbed,
		},
		{
			name:     "stub-model",
			synopsis: "-key-file <path> -verdicts <file> [-listen 127.0.0.1:8444]",
			description: "serve Anthropic's messages route over http for the model that compares a new\n" +
				"question with the answered ones: a list of verdicts, each after its own time",
			detail: "Point DISPATCH_ASK_COMPARE_MODEL_ENDPOINT at it. GET /verdicts counts the calls, and those\n" +
				"whose verdict named a question.",
			run: runStubModel,
		},
		{
			name:     "oidc-mint",
			synopsis: "-issuer <url> -audience <aud> -lifetime <duration> -sub <subject>=<file> [-sub <subject>=<file>]...",
			description: "generate a P-256 key and one ES256 token of it per -sub, each written to its own\n" +
				"file, for a cluster copy's own token issuer (cluster.sh up); prints the key's\n" +
				"public half as JSON",
			detail: "Generates one P-256 key, writes one ES256 token of it for each -sub to that -sub's file, and prints the key's\n" +
				"public half, {\"kid\", \"x\", \"y\"}, which the issuer serves. The private key is never written.",
			run: runOIDCMint,
		},
		{
			name:        "cgroup-merge",
			synopsis:    "<step dir> <cgroup.jsonl>",
			description: "reduce a cluster sampler's cgroup.jsonl to a step directory's cgroup.json",
			detail: "writes <step dir>/cgroup.json from the samples in the window of <step dir>/meta.json, and fills\n" +
				"the CPU fields of <step dir>/summary.json's replay block from the dispatch role's samples.\n" +
				"In <step dir>/step-failed.json it replaces the sampler_gap reasons: one for each role with\n" +
				"no good sample in the window, or with over 30 s of it without one. Such a reason marks the\n" +
				"step failed; the command still exits 0.",
			run: runCgroupMerge,
		},
		{
			name:     "vm-sample",
			synopsis: "-out <cgroup.jsonl> -vm <user@host:role[=cgroup dir][,role...]>... [-ssh ssh] [-interval 5s] [-until 0]",
			description: "sample the VMs' containers and the VMs themselves over ssh (vm/sample.sh) into\n" +
				"a cgroup.jsonl, the file cgroup-merge reads",
			detail: "Holds one ssh per VM running vm/sample.sh and appends every reading as a cgroup.jsonl line,\n" +
				"the file loadgen cgroup-merge reads. It stops on SIGINT or SIGTERM, and at -until.",
			run: runVMSample,
		},
		{
			name:     "cloudsql-cpu",
			synopsis: "-step <step dir> -project <project> -instance <name> [-out <file>] [-vcpus 16]",
			description: "a Cloud SQL instance's CPU over a step's window, from Cloud Monitoring; writes\n" +
				"the step's cloudsql-cpu.json",
			detail: "Reads " + cloudsqlCPUMetric + " and " + cloudsqlMemoryMetric + " over the step's\n" +
				"window, aligned to 60 s, with the metadata server's access token, and writes their means\n" +
				"and every sample as cloudsql-cpu.json.",
			run: runCloudSQLCPU,
		},
		{
			name:     "pg-statements",
			synopsis: "-step <step dir> (-pg <postgres url> | -pg-file <path>) [-top 50] [-interval 2s] [-window 0]",
			description: "reset pg_stat_statements at a step's start, sample the lock waits of pg_locks\n" +
				"over it, and write the step's pg-statements.json when the step ends (SIGTERM)",
			detail: "Resets " + pgStatementsExtension + " at the step's start, samples the lock waits of pg_locks\n" +
				"until SIGTERM, and then writes the window's slowest statements and those waits as " + pgStatementsFileName + ".",
			run: runPGStatements,
		},
		{
			name:        "pg-size",
			synopsis:    "-step <step dir> -phase start|end (-pg <postgres url> | -pg-file <path>)",
			description: "the database's size into the step's pg-size.json: -phase start, then -phase end",
			detail:      "Writes the database's size into " + pgSizeFileName + ": -phase start writes start_bytes, -phase end adds end_bytes.",
			run:         runPGSize,
		},
		{
			name:        "curves",
			synopsis:    "-out <dir> [-series " + strings.ReplaceAll(curveSeriesNames(), " or ", "|") + "] <step dir>...",
			description: "CURVES.md, curves.csv, KNEES.md, refine.txt and TREND.md from cluster step directories",
			run:         runCurves,
		},
		{
			name:     "step-check",
			synopsis: "<step dir>",
			description: "one step directory judged against acceptance A3 of dispatch://INFRA-988: the\n" +
				"step's own targets within 5% of the fixed rates of R5 (the loop's times the\n" +
				"step's factor), every offered rate of R5 and the unit sessions within 5% of\n" +
				"those targets, no proposal past 30 unit sessions at once, every measurement of\n" +
				"R6 present and a pass for each criterion of R8 that applies to the load; exit 1\n" +
				"on a failed clause or a step set aside",
			run: runStepCheck,
		},
		{
			name:     "server-latency",
			synopsis: "[flags]",
			description: "the server's time per route from a step's dispatch.log request lines, in a time\n" +
				"window or of the requests of its window-requests.txt (count, p50, p95, p99, max,\n" +
				"5xx, mean db_ms, and 429 with the latter) and a verdict per route; exit 1 on a\n" +
				"fail or no verdict",
			detail: serverLatencyHelp,
			run:    runServerLatency,
		},
		{
			name:        "codepaths",
			synopsis:    "-out <dir> [-step <step dir>] [flags]",
			description: "CODEPATHS.md and codepaths.json: a replay step's CPU and memory by code path beside the outage",
			run:         runCodepaths,
		},
		{
			name:        "backlog",
			synopsis:    "[flags]",
			description: "publish envelopes to the sessions' agent subjects (restart-step.sh); writes a JSON summary",
			detail: "Publishes -per envelopes to each of the first -sessions sessions, each session's first before\n" +
				"any second. The summary holds their ids (id_from to id_to) and counts them: published, which\n" +
				"the stream acknowledged (publish_duplicates of them as repeats), publish_errors, which failed,\n" +
				"and publish_pending, with no acknowledgement within -ack-wait. When some failed or were not\n" +
				"acknowledged, stderr gets the two counts and the first error, and the command still exits 0.\n" +
				"It exits 1 when the stream acknowledged none.",
			run: runBacklog,
		},
		{
			name:        "restart-report",
			synopsis:    "[flags]",
			description: "the backlog and duplicate report of one restart run (restart-step.sh)",
			detail:      restartReportHelp,
			run:         runRestartReport,
		},
		{
			name:        "listener-census",
			synopsis:    "-listener URL -token-file FILE -out FILE [-reads 12] [-every 5m]",
			description: "read a listener's sessions and interests repeatedly; writes counts as JSON",
			detail:      listenerCensusHelp,
			run:         runListenerCensus,
		},
		{
			name:     "route-cost",
			synopsis: "[flags]",
			description: "the server time of seven reads (four required, the comment list, two GET-IF) over\n" +
				"a step's window, from its dispatch.log access lines: each one's count, 304 count,\n" +
				"other non-2xx count and elapsed_ms p95; writes route-cost.json",
			run: runRouteCost,
		},
		{
			name:        "series-sessions",
			synopsis:    "<factor>",
			description: "print the session count of the series step at a load factor",
			run:         runSeriesSessions,
		},
		{
			name:     "open-docs-day",
			synopsis: "-from <t> -to <t> -out DIR [flags]",
			description: "a production day's document-socket lines (Cloud Logging) and pod memory (Cloud\n" +
				"Monitoring) as series.json and peak.json, and with -dispatch-url the reading file",
			detail: openDocsDayHelp,
			run:    openDocsDayRun,
		},
		{
			name:     "open-docs",
			synopsis: "[flags]",
			description: "hold a whole-number multiple of the reading file's documents open on a Dispatch,\n" +
				"each of its row's size with its row's sockets, typing, for a warm-up and a\n" +
				"measured time; writes open-docs.json. With -markers it proves that each acknowledged\n" +
				"edit is stored once, and -recount judges the files of such a run again",
			detail: openDocsDriveHelp,
			run:    openDocsDriveRun,
		},
		{
			name: "open-docs-series",
			synopsis: "-cgroup <cgroup.jsonl> -drive <open-docs.json> " +
				"(-project <p> -namespace <ns> -run <id> | -lines F | -access-log <process>=<file> ...) -out DIR [flags]",
			description: "one run of open-docs as series.json: each 15 s, each Dispatch process's working set\n" +
				"and memory.max (cgroup.jsonl), and the documents open by the run's access lines,\n" +
				"every one and the drive's own; checks each socket of open-docs.json has its line",
			detail: openDocsSeriesHelp,
			run:    openDocsSeriesRun,
		},
		{
			name:     "open-docs-judge",
			synopsis: "-series F [-target N] [-measured-from t -measured-to t] [-count drive|all] [-out DIR]",
			description: "judge one series.json, a run's or a day's, and exit 1 naming each miss: a Dispatch\n" +
				"process that ended (a day's inferred rollout passes), a limit or a reading\n" +
				"missing, a working set at 80% of its limit, a drive socket with no line, documents\n" +
				"below 95% of the target; with -out writes judge.txt and open-docs-judge.json",
			detail: openDocsJudgeHelp,
			run:    openDocsJudgeRun,
		},
		{
			name:        "trigger-sql",
			description: "print the commit-time trigger SQL (commit-trigger.sql)",
			run:         runTriggerSQL,
		},
		{
			name:        "box-busy",
			description: "print the box's busy fraction over the next 5 s, from /proc/stat",
			run:         runBoxBusy,
		},
		{
			name:     "replay-fetch",
			synopsis: "[flags]",
			description: "read a project's state at -at and its writes to -until from a Dispatch, read-only;\n" +
				"writes a replay bundle (DISPATCH_URL, DISPATCH_TOKEN_FILE)",
			run: runReplayFetch,
		},
		{
			name:        "replay-pack",
			synopsis:    "[flags]",
			description: "pack a replay bundle as deterministic zstd tar parts",
			run:         runReplayPack,
		},
		{
			name:        "replay-unpack",
			synopsis:    "-out <dir> <parts in order...>",
			description: "unpack replay-pack's parts into a directory",
			run:         runReplayUnpack,
		},
		{
			name:        "replay-verify-bundle",
			synopsis:    "-dir <bundle>",
			description: "check every file of a bundle against bundle.meta.json's sha256; print counts",
			run:         runReplayVerifyBundle,
		},
		{
			name:     "replay-seed",
			synopsis: "[flags]",
			description: "recreate a replay bundle's state on the stack through Dispatch's API, resumably\n" +
				"(public.loadtest_replay_ids maps each logged id to the local one)",
			run: runReplaySeed,
		},
		{
			name:        "replay-check-seed",
			synopsis:    "[flags]",
			description: "compare a replay seed's documents with the bundle; exit 1 on a difference",
			detail:      replayCheckSeedHelp,
			run:         runReplayCheckSeed,
		},
		{
			name:        "replay-checksum",
			synopsis:    "[flags]",
			description: "print row counts and an md5 of every version's markdown and comment body",
			run:         runReplayChecksum,
		},
		{
			name:     "replay-logical-dump",
			synopsis: "[flags]",
			description: "write a replay seed's issues, documents, asks and comments as JSON lines, with the\n" +
				"uuids and timestamps of some fields masked (its --help names them)",
			detail: replayLogicalDumpHelp,
			run:    runReplayLogicalDump,
		},
		{
			name:     "replay-plan",
			synopsis: "[flags]",
			description: "print, without a stack, the actions and requests a replay run would send (run's\n" +
				"-replay-* flags and -rng-seed), as JSON counts",
			run: runReplayPlan,
		},
	}
}

func main() {
	os.Exit(runLoadgen(os.Args[1:], os.Stdout, os.Stderr))
}

func runLoadgen(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printLoadgenUsage(stderr)
		return 2
	}
	switch args[0] {
	case "-h", "--help", "help":
		printLoadgenUsage(stdout)
		return 0
	}
	cmd := loadgenCommandNamed(args[0])
	if cmd == nil {
		_, _ = fmt.Fprintf(stderr, "loadgen: unknown command %q\n\n", args[0])
		printLoadgenUsage(stderr)
		return 2
	}
	err := cmd.run(args[1:])
	var help commandHelp
	var exit flagExitError
	var status commandExit
	switch {
	case err == nil:
		return 0
	case errors.As(err, &help):
		help.flags.SetOutput(stdout)
		help.flags.Usage()
		return 0
	case errors.As(err, &exit):
		return 2
	case errors.As(err, &status):
		return int(status)
	}
	_, _ = fmt.Fprintf(stderr, "loadgen %s: %v\n", cmd.name, err)
	return 1
}

func loadgenCommandNamed(name string) *loadgenCommand {
	i := slices.IndexFunc(loadgenCommands, func(c loadgenCommand) bool { return c.name == name })
	if i < 0 {
		return nil
	}
	return &loadgenCommands[i]
}

func printLoadgenUsage(w io.Writer) {
	const column = 19
	indent := "\n" + strings.Repeat(" ", column)
	_, _ = fmt.Fprint(w, "usage: loadgen <command> [flags]\n\ncommands:\n")
	for _, cmd := range loadgenCommands {
		description := strings.ReplaceAll(cmd.description, "\n", indent)
		if len(cmd.name) > column-3 {
			_, _ = fmt.Fprintf(w, "  %s%s%s\n", cmd.name, indent, description)
		} else {
			_, _ = fmt.Fprintf(w, "  %-*s %s\n", column-3, cmd.name, description)
		}
	}
	_, _ = fmt.Fprint(w, "\nRun \"loadgen <command> -h\" for a command's flags.\n")
}

func newCommandFlagSet(name string, handling flag.ErrorHandling) *flag.FlagSet {
	cmd := loadgenCommandNamed(name)
	if cmd == nil {
		panic("loadgen: no command " + name)
	}
	fs := flag.NewFlagSet(name, handling)
	fs.Usage = func() { printCommandHelp(fs.Output(), cmd, fs) }
	return fs
}

func printCommandHelp(w io.Writer, cmd *loadgenCommand, fs *flag.FlagSet) {
	_, _ = fmt.Fprint(w, "usage: loadgen ", cmd.name)
	if cmd.synopsis != "" {
		_, _ = fmt.Fprint(w, " ", cmd.synopsis)
	}
	_, _ = fmt.Fprintf(w, "\n\n%s\n", cmd.description)
	flags := 0
	fs.VisitAll(func(*flag.Flag) { flags++ })
	if flags > 0 {
		_, _ = fmt.Fprint(w, "\nflags:\n")
		fs.PrintDefaults()
	}
	if cmd.detail != "" {
		_, _ = fmt.Fprintf(w, "\n%s\n", cmd.detail)
	}
}

type commandHelp struct{ flags *flag.FlagSet }

func (commandHelp) Error() string { return flag.ErrHelp.Error() }

func (commandHelp) Unwrap() error { return flag.ErrHelp }

type flagExitError struct{ error }

type commandExit int

func (c commandExit) Error() string { return fmt.Sprintf("exit status %d", int(c)) }

func parseCommandFlags(fs *flag.FlagSet, args []string) error {
	handling, usage := fs.ErrorHandling(), fs.Usage
	fs.Init(fs.Name(), flag.ContinueOnError)
	fs.Usage = func() {}
	err := fs.Parse(args)
	fs.Init(fs.Name(), handling)
	fs.Usage = usage
	switch {
	case err == nil:
		return nil
	case errors.Is(err, flag.ErrHelp):
		return commandHelp{fs}
	}
	fs.Usage()
	if handling == flag.ExitOnError {
		return flagExitError{err}
	}
	return err
}

func flaglessHelp(name string, args []string) error {
	if len(args) > 0 && slices.Contains([]string{"-h", "-help", "--h", "--help"}, args[0]) {
		return commandHelp{newCommandFlagSet(name, flag.ContinueOnError)}
	}
	return nil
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
	if err := flaglessHelp("series-sessions", args); err != nil {
		return err
	}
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

func runTriggerSQL(args []string) error {
	if err := flaglessHelp("trigger-sql", args); err != nil {
		return err
	}
	fmt.Print(commitTriggerSQL)
	return nil
}

func runBoxBusy(args []string) error {
	if err := flaglessHelp("box-busy", args); err != nil {
		return err
	}
	busy, ok := boxBusy(context.Background(), boxBusyBeforeWindow)
	if !ok {
		return errors.New("/proc/stat gave no ticks")
	}
	fmt.Printf("%.4f\n", busy)
	return nil
}
