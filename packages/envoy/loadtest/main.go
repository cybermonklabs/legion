package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/loadtest/githubfake"
	"github.com/sjawhar/envoy/loadtest/signin"
)

var loadgenCommands = []struct {
	name, summary string
	run           func([]string) error
}{
	{"proxy", "Add latency to TCP connections to Postgres or the listener", runProxy},
	{"restore", "Restore a dump of production's dispatch database and record it as the copy's source", runRestore},
	{"dump", "Write a dump of a seeded database or a scrubbed copy, in the form restore loads", runDump},
	{"copy", "Guard, multiply, scrub or inspect a scratch database copy", runCopy},
	{"scrub-rules", "Print the digest of this build's privacy rules, which a scrub records in its copy", scrubRulesCommand},
	{"copy-fills", "Fill and count the scratch copy's search table before a server starts", runCopyFills},
	{"server-step", "Write a server's copy ledger, fixtures and open compatibility decisions", runServerStep},
	{"ci-lane", "Read a guarded copy's CI lane: its mode, latest control and CI record's size", func(args []string) error { return runCILaneRead(args, os.Stdout) }},
	{"mix-fetch", "Capture a day's request and session mix", runMixFetch},
	{"mix-top-up", "Write per-route rate floors from a mix and an hour's request counters", runMixTopUpFile},
	{"search-prepare", "Prepare private search pools and an aggregate availability plan before load", runSearchPrepare},
	{"mix-week", "Decide which days and hours of a captured week count, and name its peak hour", runMixWeek},
	{"mix-agents", "Make the mix of a load set by agents from a week, its peak hour and its captures", runMixAgents},
	{"mix-redact", "Redact a captured request-log entry or HTTP response to a fixture", runMixRedact},
	{"sample-filter", "Keep only the fields a stand-in reads from a sample before it enters the run", runSampleFilter},
	{"mix-credentials", "Create throwaway caller credentials for a guarded test copy", runMixCredentialsCommand},
	{"route-census", "Check which workload routes appear in the request log", runRouteCensus},
	{"seed", "Create projects, issues and comments, and Legion's work on some, through the Dispatch API", runSeed},
	{"seed-refs", "Add production-shaped references to the seed", runSeedRefs},
	{"seed-asks", "Add asks, threads and inbound references of a census's sizes to the seed, or verify them", runSeedAsks},
	{"seed-polls", "Add the polls run's fixtures to the seed through the Dispatch API", runSeedPolls},
	{"seed-lists", "Write the list seed by SQL and the readers' personal tokens through the Dispatch API", runSeedLists},
	{"seed-issue-lists", "Write the issue list's corpus by SQL and read its counts back", runSeedIssueLists},
	{"seed-tokens", "Write the readers' personal tokens through the Dispatch API", runSeedTokens},
	{"refs-shape", "Check the shape of seeded issues' references responses", runRefsShape},
	{"refs-fetch", "Write a TSV of seeded issues' references responses", runRefsFetch},
	{"run", "Run and measure one synthetic, replay or saved-mix load step", runLoad},
	{"failover", "Fail a scratch Cloud SQL instance over under a saved mix's load and look for each write it acknowledged", runFailover},
	{"failover-match", "Judge a failover run again from its journal", runFailoverMatch},
	{"probe", "Make one write of each kind and one read with each identity before a step's window", runProbe},
	{"refs-census", "Measure ordinary and largest inbound references through the Dispatch API", runRefsCensus},
	{"phase-probe", "Read phase send events for a coordinator clock bracket", phaseProbeRun},
	{"loop-seed-plan", "Plan the Verified Linux spec loop's seed without a stack", runLoopSeedPlan},
	{"loop-seed-write", "Write a spec loop seed through the Dispatch API", runLoopSeedWrite},
	{"loop-seed-check", "Compare a written spec loop seed with its plan", runLoopSeedCheck},
	{"loop-seed-export", "Export the IDs and inputs a spec loop run needs", runLoopSeedExport},
	{"plan-docs", "Count planned document versions without a stack", func(args []string) error { return runPlanDocs(args, os.Stdout) }},
	{"tables", "Render TABLES.md and pprof tops from step directories", runTables},
	{"github-fake", "Serve the load stack's GitHub with the latency sample's delays and count each call", runGitHubFake},
	{"roster-front", "Proxy the listener and add sessions to its session list and registry reads", runRosterFront},
	{"roster-sessions", "Choose added session ids from the copy and write the list shared by the replay and roster-front", runRosterSessions},
	{"pr-heads", "Write the copy's pull request heads at its multiple", runPRHeads},
	{"delivery-settings", "Give a copy that holds no delivery settings agent-infra's through the Dispatch API, and record whether it gave them", runDeliverySettings},
	{"attribution-passes", "Record a step's attribution passes and the load test's staging from the copy's database", runAttributionPasses},
	{"pod-clocks", "Record Dispatch container clocks bracketed by the isolated copy's Postgres clock", runPodClocks},
	{"pr-subscribers", "Hold sessions subscribed to a day's peak of pull requests times a multiple on the copy's heads", runPRSubscribers},
	{"webhooks", "Post signed GitHub webhooks to the copy's listener at a day's rate of each event", runWebhooks},
	{"webhook-rates", "Count a day's deliveries to the listener's GitHub route by event, action and hour", runWebhookRates},
	{"intake-check", "Compare the webhook deliveries that got a 2xx with a list of the ids that were handled", func(args []string) error { return runIntakeCheck(args, os.Stdin, os.Stdout) }},
	{"intake-fill", "Make the bucket of handled deliveries on an empty hub and fill its CI store with made-up records", func(args []string) error { return runIntakeFill(args, os.Stdout) }},
	{"intake-verifier", "Answer the listener's questions whether checks have settled on a hub without Dispatch", runIntakeVerifier},
	{"intake-agents", "Hold sessions that follow the made-up pull requests, count what they see twice and send between them", runIntakeAgents},
	{"intake-current", "Fail unless every stream of the hub has a leader and all its replicas are current", func(args []string) error { return runIntakeCurrent(args, os.Stdout) }},
	{"intake-bad", "Send one delivery that the handler refuses for good and one that fails at each try", func(args []string) error { return runIntakeBad(args, os.Stdout) }},
	{"intake-handled", "Write which accepted deliveries the listener handled, and when, from its bucket of handled deliveries", func(args []string) error { return runIntakeHandled(args, os.Stdout) }},
	{"intake-judge", "Print the verdict of the webhook intake's check, one line for each of its sentences", func(args []string) error { return runIntakeJudge(args, os.Stdout) }},
	{"copy-vectors", "Count a copy's vectors by the embedder that made them, before a run and after it", runCopyVectors},
	{"warm-migrate", "Read the rows that migrate looks up into the copy's memory, before a migrate step", runWarmMigrate},
	{"seed-finish", "Wait for the seed to settle, vacuum and install the commit-time trigger", runSeedFinish},
	{"ask-comparison", "Measure what comparing a new question with the answered ones costs", runAskComparisonCommand},
	{"stub-model", "Serve a list of verdicts for the model that compares a new question with the answered ones", runStubModel},
	{"stub-embed", "Serve deterministic embeddings over HTTPS", runStubEmbed},
	{"stub-merge-window", "Serve the merge window's conflict worker's questions, each answered clean after a sampled time", runStubMergeWindow},
	{"stub-chat", "Serve the Anthropic Messages calls of the command bar's card and of Rewrite and Define over HTTPS, each call at a sampled time", runStubChat},
	{"stub-identity", "Serve Google's sign-in for Dispatch's client over HTTPS, each token answer at a sampled time", runStubIdentity},
	{"stub-broker", "Serve the secrets broker's routes Dispatch calls, holding no record, each answered after a sampled time", runStubBroker},
	{"stub-legion", "Serve each project's Legion daemon's whole reads and publish its state events, at the day's times, sizes and rates", runStubLegion},
	{"legion-settings", "Name the Legion daemons' stand-in in each project's Legion setting through the Dispatch API", runLegionSettings},
	{"stub-file-store", "Serve the Cloud Storage calls of Dispatch's file store over HTTPS, holding generated bytes of each recorded size", runStubFileStore},
	{"file-store-rewrite", "Give the copy's byteless file versions the sums of generated bytes of their sizes", runFileStoreRewrite},
	{"oidc-mint", "Mint tokens and print the public key for a test issuer", runOIDCMint},
	{"cgroup-merge", "Reduce cgroup samples to a step directory's cgroup.json", runCgroupMerge},
	{"cloudsql-cpu", "Read a step's Cloud SQL CPU and memory from Cloud Monitoring", runCloudSQLCPU},
	{"shape-price", "Price a Cloud SQL shape a month from catalog-fetch's file of Cloud Billing Catalog SKUs: regional, zonal, committed use and a second region", runShapePrice},
	{"catalog-fetch", "Read every Cloud SQL SKU of the Cloud Billing Catalog API into one file for shape-price", runCatalogFetch},
	{"production-flags", "Read a Cloud SQL instance's database flags from the Admin API into one file, to which cluster.sh holds a scratch instance before any load", runProductionFlags},
	{"pod-cpu", "Write db-cpu.json from the Postgres pod's cgroup samples", runPodCPU},
	{"scrape-processes", "Scrape metrics from each Dispatch pod", runScrapeProcesses},
	{"fleet-peers", "Record Dispatch processes from the copy's database", runFleetPeers},
	{"judge-input", "Assemble the inputs for loadgen judge", runJudgeInput},
	{"job-files", "Write framed step files to stdout for Cloud Logging", runJobFiles},
	{"job-files-fetch", "Reassemble framed step files from Cloud Logging", runJobFilesFetch},
	{"judge", "Judge a run and write report.json and REPORT.md", runJudge},
	{"search-times", "Write each search request's time and marks in a judged run's window from Cloud Logging", runSearchTimes},
	{"shapes-report", "Judge each candidate Cloud SQL shape's runs at ten times, apply the late-run rules and name the shape or the next wave", runShapesReport},
	{"campaign-plan", "Plan one dump's shape runs: its restores, each wave's start and end, and whether each replay starts within 24 hours of the dump's snapshot", runCampaignPlan},
	{"campaign", "Run the campaign of candidate Cloud SQL shapes at ten times from the issue pod: its copies, its waves of shape runs as Jobs, their judging and the next wave, taken up again from its state", runCampaign},
	{"campaign-records", "Restore the records a campaign keeps off its pod into a directory, or delete them once each attempt claim they name has a recorded deletion", runCampaignRecords},
	{"recall-dispose", "Dispose of one retained recall claim after recorded all-consumer last use and durable public records", runRecallDispose},
	{"recall-observe", "Observe one frozen ten-times shape-A copy without a qualifying recall verdict", runRecallObserve},
	{"recall-sessions", "Inside a prepared recall writer, confirm that its check's tagged database sessions ended", runRecallSessions},
	{"effects", "Check write, numbering, cycle and frame-order invariants", runEffects},
	{"prod-latency", "Compare production p95 from metrics and request logs", runProdLatency},
	{"production-peak", "Read production's busiest hour and the listener's peak live sessions over the day before a dump's snapshot", runProductionPeak},
	{"pg-statements", "Record Postgres statement deltas and lock waits", runPGStatements},
	{"after-hour", "Count search_items_queue and search_term_queue on Dispatch's servers started again after a shape run's measured step, to its bound", runAfterHour},
	{"server-log", "Run a server, keep what it writes in files and write one line for each search answer", runServerLog},
	{"server-log-read", "Print the log that server-log keeps, from a time, a position or its last lines, and follow it", runServerLogRead},
	{"kept-lines", "Keep the lines of a shape run's Dispatch pods INFRA-7302's checks read, with each pod's coverage of each period", runKeptLinesCommand},
	{"upkeep-lines", "Summarize what the server's index upkeep did in a shape run's Dispatch pods' logs: its loop, statements, refusals and gauge", runUpkeepLinesCommand},
	{"pg-size", "Record the database size before or after a step", runPGSize},
	{"hnsw-count", "Count each HNSW index's bytes and distinct values, and refuse a copy whose graphs grew too little", runHNSWCount},
	{"graph-walkable", "Read whether each large meaning graph a search walks is walkable now, or wait until each one is", runGraphWalkable},
	{"meaning-bounds", "Print each kind's exact-read bound in a Dispatch build's store source, as graph-walkable's -bound", runMeaningBounds},
	{"prewarm-rate", "Read the rate at which Dispatch's meaning-vector prewarm read its graphs, from its pass-end log lines", runPrewarmRate},
	{"background", "Count the owed work of each background loop R20 covers, and raise each re-mark loop at a run's start", runBackground},
	{"tree-fill", "Print the display tree fill's version and whether it is done on the copy", runTreeFill},
	{"curves", "Judge steps, plot load curves and find where the series stops passing", runCurves},
	{"server-latency", "Judge the server's time per route from a step's request lines", runServerLatency},
	{"accesslog", "Report each route's counts and times from Dispatch's access log, or judge them against the read limits", runAccessLog},
	{"issue-list-forms", "Print each scheduled form of an issue-list mix over its corpus", runIssueListForms},
	{"issue-list-totals", "Compare the issue lists' page totals with their forms' counts by SQL", runIssueListTotals},
	{"continuation-cost", "Time the continued issue lists as one caller and judge what they read", runContinuationCost},
	{"listener-census", "Count the listener's sessions and their notification topics", runListenerCensus},
	{"read-limits-verdict", "Check a step's delivered requests and server latency against the read limits", runReadLimitsVerdict},
	{"codepaths", "Break down a step's CPU and memory by code path", runCodepaths},
	{"backlog", "Publish a backlog to the sessions' agent subjects", runBacklog},
	{"restart-report", "Report backlog delivery and duplicates after a restart", runRestartReport},
	{"prewarm-report", "Time a Cloud SQL restart under a replay until the search family's p95 is back within its limit and its graphs are walkable", runPrewarmReport},
	{"route-cost", "Report seven reads' server times, statuses and conditional validators over a step's measured window", runRouteCost},
	{"series-sessions", "Print the session count for a load factor", runSeriesSessions},
	{"open-docs-day", "Read a production day's document sockets and pod memory", openDocsDayRun},
	{"open-docs", "Hold a multiple of a day's open documents on a Dispatch", openDocsDriveRun},
	{"open-docs-lists", "List a copy's documents for open-docs -docs and -fallback", openDocsListsRun},
	{"open-docs-series", "Write one open-docs run as series.json", openDocsSeriesRun},
	{"open-docs-judge", "Judge one open-docs series.json and name each miss", openDocsJudgeRun},
	{"open-docs-reading", "Print the reading of open documents open-docs holds without -mix", func(args []string) error { return runOpenDocsReading(args, os.Stdout) }},
	{"neighbour-profile", "Read the stored series of the replayed hour into the neighbour load's profile: each database's source, schedule and sizes, and each group's targets by minute; -check recomputes a stored one", runNeighbourProfile},
	{"neighbour-schema", "Read the schema migrations each neighbour database takes, at its service's release, with git", runNeighbourSchema},
	{"neighbour-seed", "Make each neighbour database's test-owned database: its schema's migrations and synthetic rows at its measured sizes", runNeighbourSeed},
	{"neighbour-drive", "Run each neighbour database's statements at the multiple of their calls in each minute and write neighbour.json", runNeighbourDrive},
	{"neighbour-hours", "Read the hours of the other databases' load before a moment, and say whether the calibrated hour still stands for their busiest", runNeighbourHours},
	{"neighbour-cpu", "Read the run's instance for each neighbour group's CPU and block accesses by minute beside its targets, and judge a calibration", runNeighbourCPU},
	{"connection-memory-states", "Record Dispatch's database sessions by pool, and hold the states between which connection-memory divides the instance's memory", runConnectionMemoryStates},
	{"connection-memory", "Read from Cloud Monitoring what one of Dispatch's database sessions takes of a shape run's instance and what is left for the file cache", runConnectionMemory},
	{"server-speed", "Time one fixed computation on the server, over no table, to compare two instances' processors or an idle one with a busy one", runServerSpeed},
	{"server-network", "Take rows that the server makes itself on every connection at once, to measure the most bytes an idle instance sends", runServerNetwork},
	{"server-round-trip", "Time SELECT 1 on one open connection, by the way that Dispatch's servers connect, for the round trip that each of their statements waits for", runServerRoundTrip},
	{"link-load", "Send one load at a steady rate to an idle instance, directly or through the Cloud SQL Auth Proxy, for link-cost to read", runLinkLoad},
	{"link-cost", "Read what the Cloud SQL Auth Proxy costs an instance for a gigabyte, for a call and for a second of work", runLinkCost},
	{"trigger-sql", "Print the commit-time trigger SQL", runTriggerSQL},
	{"box-busy", "Print the box's busy CPU fraction over " + boxBusyBeforeWindow.String(), runBoxBusy},
	{"replay-fetch", "Capture a project's state and writes as a replay bundle", runReplayFetch},
	{"replay-input", "Print the replay manifest or residual notes the binary carries", func(args []string) error { return runReplayInput(args, os.Stdout) }},
	{"replay-pack", "Pack a replay bundle as deterministic zstd tar parts", runReplayPack},
	{"replay-unpack", "Unpack replay bundle parts into a directory", runReplayUnpack},
	{"replay-verify-bundle", "Verify a bundle's SHA-256 checksums and print counts", runReplayVerifyBundle},
	{"replay-seed", "Recreate a replay bundle's state through the Dispatch API", runReplaySeed},
	{"replay-creator-sql", "Print the statement that gives a replay seed's project the creation replay-seed writes", runReplayCreatorSQL},
	{"replay-seed-named", "Refuse a replay manifest whose seed none of the repository's manifests names", runReplaySeedNamed},
	{"replay-check-seed", "Compare a replay seed's documents with the bundle", runReplayCheckSeed},
	{"replay-checksum", "Print row counts and content checksums for a replay seed", runReplayChecksum},
	{"replay-logical-dump", "Dump replay documents and comments with IDs and timestamps masked", runReplayLogicalDump},
	{"mix-targets", "Count by route and caller the requests of a saved-mix run that find no item on the copy, before a server is up", runMixTargets},
	{"replay-plan", "Count what a replay or saved-mix run would send without a stack", runReplayPlanCommand},
	{"schedule-check", "Check a saved-mix run's schedule against its mix and flags without a copy record or a stack", func(args []string) error { return runScheduleCheck(args, os.Stdout) }},
}

// liftDefaultStatementTimeout starts each of this process's database sessions with no default
// statement_timeout: loadgen signs in to a copy as the server's own role, whose sessions a migration
// of the server ends at 30 s, and a count of a copy at ten times takes longer.
func liftDefaultStatementTimeout() error {
	return os.Setenv("PGOPTIONS", strings.TrimSpace("-c statement_timeout=0 "+os.Getenv("PGOPTIONS")))
}

func main() {
	if err := liftDefaultStatementTimeout(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code, _ := runLoadgen(os.Args[1:], os.Stdout, os.Stderr)
	os.Exit(code)
}

func runGitHubFake(args []string) error {
	fs := newCommandFlagSet("github-fake", githubfake.Synopsis, githubfake.Description)
	flags := githubfake.RegisterFlags(fs)
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	command, err := flags.Command(ctx)
	if err != nil {
		return err
	}
	return githubfake.Serve(ctx, command, os.Stderr)
}

func printLoadgenUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "usage: loadgen <command> [flags]\n\ncommands:")
	for _, cmd := range loadgenCommands {
		_, _ = fmt.Fprintf(w, "  %-21s %s\n", cmd.name, cmd.summary)
	}
	_, _ = fmt.Fprintln(w, "\nRun \"loadgen <command> -h\" for the command's usage and flags.")
	_, _ = fmt.Fprintf(w, "\nA command names a person to Dispatch in the X-Dispatch-User header, or, with %s (the address of\n", signin.IssuerEnv)
	_, _ = fmt.Fprintf(w, "loadgen stub-identity) and %s (the PEM roots of its certificate) set, signs the person in through\n", signin.RootsEnv)
	_, _ = fmt.Fprintln(w, "the server's /auth/start and /auth/callback at that issuer once and sends the session's cookies.")
}

func runLoadgen(args []string, stdout, stderr io.Writer) (int, *flag.FlagSet) {
	if len(args) == 0 {
		printLoadgenUsage(stderr)
		return 2, nil
	}
	switch args[0] {
	case "-h", "--help", "help":
		printLoadgenUsage(stdout)
		return 0, nil
	}
	for _, cmd := range loadgenCommands {
		if cmd.name != args[0] {
			continue
		}
		err := cmd.run(args[1:])
		if err == nil {
			return 0, nil
		}
		var help commandHelp
		if errors.As(err, &help) {
			help.flags.SetOutput(stdout)
			help.flags.Usage()
			return 0, help.flags
		}
		status, message := 1, withoutRowText(err).Error()
		switch cmd.name {
		case "copy", "copy-fills", "restore", "dump":
			message = onOneLine(message)
		}
		var badFlags commandFlagError
		if errors.As(err, &badFlags) {
			message = safeFlagDiagnostic(message)
			status = 2
		}
		var withStatus exitStatusError
		if errors.As(err, &withStatus) {
			status = withStatus.status
		}
		_, _ = fmt.Fprintf(stderr, "loadgen %s: %s\n", cmd.name, message)
		return status, nil
	}
	_, _ = fmt.Fprintf(stderr, "loadgen: unknown command %q\n\n", args[0])
	printLoadgenUsage(stderr)
	return 2, nil
}

func newCommandFlagSet(name, synopsis, description string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.Usage = func() {
		w := fs.Output()
		_, _ = fmt.Fprintf(w, "usage: loadgen %s", name)
		if synopsis != "" {
			_, _ = fmt.Fprintf(w, " %s", synopsis)
		}
		_, _ = fmt.Fprintf(w, "\n\n%s\n", description)
		fs.PrintDefaults()
	}
	return fs
}

type commandHelp struct{ flags *flag.FlagSet }

func (commandHelp) Error() string { return flag.ErrHelp.Error() }
func (commandHelp) Unwrap() error { return flag.ErrHelp }

type commandFlagError struct{ error }

type exitStatusError struct {
	status int
	err    error
}

func (e exitStatusError) Error() string { return e.err.Error() }
func (e exitStatusError) Unwrap() error { return e.err }

func safeFlagDiagnostic(text string) string {
	switch {
	case strings.HasPrefix(text, "flag needs an argument: -"):
		return text
	case strings.HasPrefix(text, "flag provided but not defined: -"):
		return "flag provided but not defined (argument not printed); see -h"
	}
	for _, form := range []struct{ prefix, before string }{
		{"invalid value ", " for flag -"},
		{"invalid boolean value ", " for -"},
	} {
		value, ok := strings.CutPrefix(text, form.prefix)
		if !ok {
			continue
		}
		quoted, err := strconv.QuotedPrefix(value)
		if err != nil {
			break
		}
		tail, ok := strings.CutPrefix(value[len(quoted):], form.before)
		if name, reason, found := strings.Cut(tail, ": "); ok && found {
			return "invalid value for -" + name + " (value not printed): " + reason + "; see -h"
		}
	}
	return "invalid flag syntax (argument not printed); see -h"
}

func parseCommandFlags(fs *flag.FlagSet, args []string) error {
	out, usage := fs.Output(), fs.Usage
	var badFlags bool
	fs.SetOutput(io.Discard)
	fs.Usage = func() { badFlags = true }
	err := parseArgs(fs, args)
	fs.SetOutput(out)
	fs.Usage = usage

	switch {
	case errors.Is(err, flag.ErrHelp):
		return commandHelp{fs}
	case badFlags:
		return commandFlagError{err}
	default:
		return err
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
	fs := newCommandFlagSet("series-sessions", "<factor>", "Prints the number of sessions for the given positive load factor.")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("name one factor")
	}
	f, err := strconv.ParseFloat(fs.Arg(0), 64)
	if err != nil || !finite(f) || f <= 0 {
		return fmt.Errorf("factor %q is not a positive number", fs.Arg(0))
	}
	fmt.Println(seriesSessions(f))
	return nil
}

func runTriggerSQL(args []string) error {
	fs := newCommandFlagSet("trigger-sql", "", "Prints the SQL that installs the commit-time trigger used by loadgen run.")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	fmt.Print(commitTriggerSQL)
	return nil
}

func runOpenDocsReading(args []string, w io.Writer) error {
	fs := newCommandFlagSet("open-docs-reading", "", "Prints "+openDocsDefaultMixName+", the reading of open documents the binary carries, which loadgen open-docs holds without -mix.")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	_, err := w.Write(openDocsDefaultMix)
	return err
}

func runBoxBusy(args []string) error {
	fs := newCommandFlagSet("box-busy", "", fmt.Sprintf("Reads /proc/stat for %s and prints the box's busy fraction (0 to 1).", boxBusyBeforeWindow))
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	busy, ok := boxBusy(context.Background(), boxBusyBeforeWindow)
	if !ok {
		return errors.New("/proc/stat gave no ticks")
	}
	fmt.Printf("%.4f\n", busy)
	return nil
}
