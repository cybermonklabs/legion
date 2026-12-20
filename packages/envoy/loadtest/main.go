// Command loadgen is the Dispatch load-test harness: it seeds a local stack through Dispatch's
// API, runs one load step (sessions on NATS, an event generator, a request generator, dashboard
// live sockets, samplers and profiles) and renders the tables of one or more steps. stack.sh,
// run-step.sh and run-series.sh drive it; every endpoint and token comes from the stack's
// stack.json (guard.go).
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
)

var loadgenCommands = []struct {
	name, summary string
	run           func([]string) error
}{
	{"proxy", "Add latency to TCP connections to Postgres or the listener", runProxy},
	{"restore", "Restore a dump of production's dispatch database and record it as the copy's source", runRestore},
	{"copy", "Guard, multiply, scrub or inspect a scratch database copy", runCopy},
	{"mix-fetch", "Capture a day's request and session mix", runMixFetch},
	{"mix-redact", "Redact a captured request-log entry or HTTP response to a fixture", runMixRedact},
	{"route-census", "Check which workload routes appear in the request log", runRouteCensus},
	{"seed", "Create projects, issues and comments through the Dispatch API", runSeed},
	{"seed-refs", "Add production-shaped references to the seed", runSeedRefs},
	{"seed-polls", "Add the polls run's fixtures to the seed through the Dispatch API", runSeedPolls},
	{"refs-shape", "Check the shape of seeded issues' references responses", runRefsShape},
	{"refs-fetch", "Write a TSV of seeded issues' references responses", runRefsFetch},
	{"run", "Run and measure one synthetic, replay or saved-mix load step", runLoad},
	{"loop-seed-plan", "Plan the Verified Linux spec loop's seed without a stack", runLoopSeedPlan},
	{"loop-seed-write", "Write a spec loop seed through the Dispatch API", runLoopSeedWrite},
	{"loop-seed-check", "Compare a written spec loop seed with its plan", runLoopSeedCheck},
	{"loop-seed-export", "Export the IDs and inputs a spec loop run needs", runLoopSeedExport},
	{"plan-docs", "Count planned document versions without a stack", runPlanDocs},
	{"tables", "Render TABLES.md and pprof tops from step directories", runTables},
	{"github-fake", "Serve the load stack's GitHub with the latency sample's delays and count each call", runGitHubFake},
	{"pr-heads", "Write the copy's pull request heads at its multiple", runPRHeads},
	{"ci-revisions-seed", "Fill the copy's CI record for every seeded head through Dispatch's reader", runCIRevisionsSeed},
	{"seed-finish", "Wait for the seed to settle, vacuum and install the commit-time trigger", runSeedFinish},
	{"stub-embed", "Serve deterministic embeddings over HTTPS", runStubEmbed},
	{"stub-merge-window", "Serve the merge window's conflict worker's questions, each answered clean after a sampled time", runStubMergeWindow},
	{"stub-chat", "Serve the answerer's chat completions and Rewrite and Define's messages over HTTPS, each call at a sampled time", runStubChat},
	{"oidc-mint", "Mint tokens and print the public key for a test issuer", runOIDCMint},
	{"cgroup-merge", "Reduce cgroup samples to a step directory's cgroup.json", runCgroupMerge},
	{"vm-sample", "Sample VM and container cgroups over SSH", runVMSample},
	{"cloudsql-cpu", "Read a step's Cloud SQL CPU and memory from Cloud Monitoring", runCloudSQLCPU},
	{"pod-cpu", "Write db-cpu.json from the Postgres pod's cgroup samples", runPodCPU},
	{"scrape-processes", "Scrape metrics from each Dispatch pod", runScrapeProcesses},
	{"fleet-peers", "Record Dispatch processes from the copy's database", runFleetPeers},
	{"judge-input", "Assemble the inputs for loadgen judge", runJudgeInput},
	{"job-files", "Write framed step files to stdout for Cloud Logging", runJobFiles},
	{"job-files-fetch", "Reassemble framed step files from Cloud Logging", runJobFilesFetch},
	{"judge", "Judge a run and write report.json and REPORT.md", runJudge},
	{"effects", "Check write, numbering, cycle and frame-order invariants", runEffects},
	{"prod-latency", "Compare production p95 from metrics and request logs", runProdLatency},
	{"pg-statements", "Record Postgres statement deltas and lock waits", runPGStatements},
	{"pg-size", "Record the database size before or after a step", runPGSize},
	{"background", "Count the owed work of each background loop R20 covers, and raise each re-mark loop at a run's start", runBackground},
	{"curves", "Judge steps, plot load curves and find where the series stops passing", runCurves},
	{"step-check", "Check one step against the spec loop's acceptance criteria", runStepCheck},
	{"server-latency", "Judge the server's time per route from a step's request lines", runServerLatency},
	{"codepaths", "Break down a step's CPU and memory by code path", runCodepaths},
	{"backlog", "Publish a backlog to the sessions' agent subjects", runBacklog},
	{"restart-report", "Report backlog delivery and duplicates after a restart", runRestartReport},
	{"series-sessions", "Print the session count for a load factor", runSeriesSessions},
	{"open-docs-day", "Read a production day's document sockets and pod memory", openDocsDayRun},
	{"open-docs", "Hold a multiple of a day's open documents on a Dispatch", openDocsDriveRun},
	{"open-docs-series", "Write one open-docs run as series.json", openDocsSeriesRun},
	{"open-docs-judge", "Judge one open-docs series.json and name each miss", openDocsJudgeRun},
	{"trigger-sql", "Print the commit-time trigger SQL", runTriggerSQL},
	{"box-busy", "Print the box's busy CPU fraction over " + boxBusyBeforeWindow.String(), runBoxBusy},
	{"replay-fetch", "Capture a project's state and writes as a replay bundle", runReplayFetch},
	{"replay-pack", "Pack a replay bundle as deterministic zstd tar parts", runReplayPack},
	{"replay-unpack", "Unpack replay bundle parts into a directory", runReplayUnpack},
	{"replay-verify-bundle", "Verify a bundle's SHA-256 checksums and print counts", runReplayVerifyBundle},
	{"replay-seed", "Recreate a replay bundle's state through the Dispatch API", runReplaySeed},
	{"replay-check-seed", "Compare a replay seed's documents with the bundle", runReplayCheckSeed},
	{"replay-checksum", "Print row counts and content checksums for a replay seed", runReplayChecksum},
	{"replay-logical-dump", "Dump replay documents and comments with IDs and timestamps masked", runReplayLogicalDump},
	{"replay-plan", "Count what a replay or saved-mix run would send without a stack", runReplayPlanCommand},
}

func main() {
	code, _ := runLoadgen(os.Args[1:], os.Stdout, os.Stderr)
	os.Exit(code)
}

// runGitHubFake runs the fake until SIGINT or SIGTERM.
func runGitHubFake(args []string) error {
	fs := newCommandFlagSet("github-fake", githubfake.Synopsis, githubfake.Description)
	flags := githubfake.RegisterFlags(fs)
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	command, err := flags.Command()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return githubfake.Serve(ctx, command, os.Stderr)
}

func printLoadgenUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "usage: loadgen <command> [flags]\n\ncommands:")
	for _, cmd := range loadgenCommands {
		_, _ = fmt.Fprintf(w, "  %-21s %s\n", cmd.name, cmd.summary)
	}
	_, _ = fmt.Fprintln(w, "\nRun \"loadgen <command> -h\" for the command's usage and flags.")
}

// runLoadgen returns the exit status and, for subcommand help, the flag set it printed.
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
		status, message := 1, err.Error()
		var badFlags commandFlagError
		if errors.As(err, &badFlags) {
			message = safeFlagDiagnostic(message)
			status = 2
		}
		_, _ = fmt.Fprintf(stderr, "loadgen %s: %s\n", cmd.name, message)
		return status, nil
	}
	_, _ = fmt.Fprintf(stderr, "loadgen: unknown command %q\n\n", args[0])
	printLoadgenUsage(stderr)
	return 2, nil
}

// newCommandFlagSet installs usage from a synopsis and description.
// An empty synopsis prints only the command name on the usage line.
// Commands that set their own fs.Usage can pass empty strings for both.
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

// commandFlagError retains the parser's diagnostic for callers but never
// sends it to stderr unfiltered: Go's flag errors can quote arbitrary input.
type commandFlagError struct{ error }

func safeFlagDiagnostic(text string) string {
	switch {
	case strings.HasPrefix(text, "flag needs an argument: -"):
		return text // The parser names only the registered flag.
	case strings.HasPrefix(text, "flag provided but not defined: -"):
		return "flag provided but not defined (argument not printed); see -h"
	}
	// Go words a bad value "invalid value %q for flag -NAME: ..." and a bad boolean
	// "invalid boolean value %q for -NAME: ...".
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
		// The quoted value ends before the registered flag's name. The
		// setters must not include raw argument values in their reasons.
		tail, ok := strings.CutPrefix(value[len(quoted):], form.before)
		if name, reason, found := strings.Cut(tail, ": "); ok && found {
			return "invalid value for -" + name + " (value not printed): " + reason + "; see -h"
		}
	}
	return "invalid flag syntax (argument not printed); see -h"
}

func parseCommandFlags(fs *flag.FlagSet, args []string) error {
	out, usage := fs.Output(), fs.Usage
	// The flag package prints errors itself, and can quote raw input. Leave
	// printing to the dispatcher, which sends help and errors to separate streams.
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
		return err // Includes credential refusals from parseArgs, which omit the value.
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
