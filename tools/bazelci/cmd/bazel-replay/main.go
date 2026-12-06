// Command bazel-replay replays the recorded ci.yaml runs of a window through a simulated Bazel
// cache, as dispatch://INFRA-7803's R10 asks before the cut-over, and predicts R11's wall times.
//
// It takes the method of the issue's static estimate (union_reach.py: each change reaches the
// targets that read its files; a merge-group build's tree holds main, the builds ahead and its
// own change) and adds what the estimate lacked:
//
//   - the recorded pull-request runs and merge-group builds of the window (gh api, by event and
//     day, or saved pages of the same shape), each started at its recorded start, a cancelled
//     run cut at its recorded end;
//   - each run's tree from a blobless clone (git.go), so a target's key is the content of the
//     files it reads (sim.go): two runs share a result exactly where those files agree;
//   - the Bazel graph of the required targets (graph.go), which holds the Bun and browser
//     targets, data and aggregates such as //:tree;
//   - each test's time from the bazel-results-* artifacts' build events (times.go, through
//     tools/bazelci/bep), each job's fixed cost and cores, and the shard plan (plan.go).
//
// It simulates every run cold (no lookup hits), warm under the upload job (a run's results
// readable when the run and its upload end), and warm under writes as each test ends, and prints
// the runner-minutes per merged change, the cache's own cost per merged change (cost.go), the
// share of each merge-group build's test seconds that run again although a build ahead ran the
// same target with the same inputs, R11's predicted wall times, and the 20 targets with the most
// executed minutes.
//
// The model. A run starts at its recorded start (run_started_at). Its changes job takes the
// changes job's fixed cost; then each job with a requested target starts, takes its fixed cost,
// and runs its targets in the plan's order on as many workers as its runner has cores, each
// tagged exclusive alone after the others. A merge-group build requests every target, a
// pull-request run every one but the held-back suites'. A worker that reaches a target looks it
// up: the warm cache holds every target at main's head at the window's start; a target whose key
// a run executed is readable at that run's end plus the upload's time (upload job), or at the
// test's end (writes as each test ends); a fork's run has no remote cache and writes nothing. A
// cancelled run stops at its recorded end and writes what ended before it; any other run ends
// when its last job ends. A run's wall time is its last job's end less its start; its runner
// time, each job's span. A target's time is its build events' test time; a build-only target's
// is 0. The cache's cost (cost.go, sim.go): each entry lookup is one request of the job's
// bazel-remote, which starts empty. A job first looks up the build spawns its requested targets
// need (from the compact execution logs, logs.go), each keyed by the files its own target reads;
// a served test adds one request and its bytes for each blob under testlogs, and a spawn that runs
// on the runner fetches each input a served spawn made (--remote_download_minimal). Sizes come
// from the logs, from a test's manifest.json where its log has none. A merge-group build's upload
// writes every executed entry, a pull-request run's its tests' alone (R3); a later write of an
// entry writes its index row alone. Storage is in byte-hours, as S3 meters it
// (tools/bazelci/bytehours): each entry from its write, under the spec's lifecycle rules.
//
// Inputs of the full replay (each a file the change's own full run gives):
//
//	--graph        bazel query 'deps(<required targets>)' --output=streamed_jsonproto at its head
//	--artifacts    its downloaded bazel-results-* artifacts (each bep.json, and the manifest.json
//	               and execution-log.binpb.zst beside it)
//	--fixed-costs  each job's start to first Bazel action and analysis seconds, cores, upload
//	               seconds (plan.go, FixedCosts)
//	--shard-plan   {"jobs": [{"name", "architecture", "targets"}, ...]}, or --required with
//	               "<label> <x86_64|arm64> [<job>]" lines for the plan's rule
//	--held-back    the held-back slow suites' targets, one label a line
//
// and the runs: gh api (or --runs with pages --save-runs wrote), mapped through --git-dir.
// With --dry-run it reads and maps the runs only, and prints how many it could map. With
// --cost-out it also writes its cost per merged change as JSON, for the cost reading.
//
// Its subcommand costs is the cost reading after the cut-over (costs.go): the cost the jobs'
// request records and the bucket's listings give, beside this estimate.
//
// Exit codes: 0 done, 1 a failure, 2 a usage error.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/bazelci/internal/shell"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := execute(ctx, os.Args, os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}

// usageError is a command line the program cannot run; it exits 2.
type usageError struct{ err error }

func (u usageError) Error() string { return u.err.Error() }

// noArgs refuses every positional argument, as a usageError.
func noArgs(_ *cobra.Command, args []string) error {
	if len(args) > 0 {
		return usageError{fmt.Errorf("no arguments are taken, and %q was given", args)}
	}
	return nil
}

func execute(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	line := []string{filepath.Base(argv[0])}
	for _, a := range argv[1:] {
		line = append(line, shell.Quote(a))
	}
	fmt.Fprintln(stdout, strings.Join(line, " "))
	root := newRoot(stdout, stderr)
	root.SetArgs(argv[1:])
	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	fmt.Fprintf(stderr, "bazel-replay: %v\n", err)
	var usage usageError
	if errors.As(err, &usage) {
		return 2
	}
	return 1
}

type options struct {
	repo, workflow        string
	since, until          string
	runs                  []string
	saveRuns              string
	gitDir                string
	dryRun                bool
	graph, required, plan string
	heldBack, artifacts   string
	fixedCosts            string
	shardsX86, shardsArm  int
	costOut               string
}

func newRoot(stdout, stderr io.Writer) *cobra.Command {
	o := &options{}
	root := &cobra.Command{
		Use:           "bazel-replay",
		Short:         "Replay the recorded ci.yaml runs of a window through a simulated Bazel cache (INFRA-7803 R10, R11)",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.run(cmd.Context(), stdout, stderr)
		},
	}
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddCommand(newCosts(stdout))
	f := root.Flags()
	f.StringVar(&o.repo, "repo", "cybermonklabs/legion", "the repository")
	f.StringVar(&o.workflow, "workflow", "ci.yaml", "the workflow whose runs are replayed")
	f.StringVar(&o.since, "since", "", "the window's start, RFC 3339 (default: --until less 7 days)")
	f.StringVar(&o.until, "until", "", "the window's end, RFC 3339 (default: now, to the hour)")
	f.StringArrayVar(&o.runs, "runs", nil, "a file of saved `gh api --paginate` pages of the workflow's runs, in place of reading GitHub (repeatable)")
	f.StringVar(&o.saveRuns, "save-runs", "", "write each page gh api reads to this file, which --runs reads back")
	f.StringVar(&o.gitDir, "git-dir", "", "the blobless bare clone to read trees from, made where absent (default: $TMPDIR/bazel-replay/<owner>-<repo>.git)")
	f.BoolVar(&o.dryRun, "dry-run", false, "read and map the runs only, and print how many it could map")
	f.StringVar(&o.graph, "graph", "", "bazel query 'deps(<required targets>)' --output=streamed_jsonproto at the change's head")
	f.StringVar(&o.required, "required", "", "the required targets, one a line: <label> <x86_64|arm64> [<job>]; with no --shard-plan, the plan's rule splits them")
	f.StringVar(&o.plan, "shard-plan", "", `the jobs and their targets: {"jobs": [{"name", "architecture", "targets"}, ...]}`)
	f.StringVar(&o.heldBack, "held-back", "", "the held-back slow suites' targets, one label a line: a pull-request run does not request them")
	f.StringVar(&o.artifacts, "artifacts", "", "a directory of downloaded bazel-results-* artifacts; every bep.json under it is read")
	f.StringVar(&o.fixedCosts, "fixed-costs", "", "each job's fixed cost and cores, and the upload's time (JSON; see plan.go's FixedCosts)")
	f.IntVar(&o.shardsX86, "shards-x86-64", 6, "x86-64 shards, with no --shard-plan")
	f.IntVar(&o.shardsArm, "shards-arm64", 4, "arm64 shards, with no --shard-plan")
	f.StringVar(&o.costOut, "cost-out", "", "write the cost per merged change under each write path to this JSON file, which costs --estimate reads")
	return root
}

func (o *options) window() (since, until time.Time, err error) {
	until = time.Now().UTC().Truncate(time.Hour)
	if o.until != "" {
		if until, err = time.Parse(time.RFC3339, o.until); err != nil {
			return since, until, usageError{fmt.Errorf("--until: %w", err)}
		}
	}
	since = until.Add(-7 * 24 * time.Hour)
	if o.since != "" {
		if since, err = time.Parse(time.RFC3339, o.since); err != nil {
			return since, until, usageError{fmt.Errorf("--since: %w", err)}
		}
	}
	if !since.Before(until) {
		return since, until, usageError{fmt.Errorf("the window %s .. %s is empty", since.Format(time.RFC3339), until.Format(time.RFC3339))}
	}
	return since.UTC(), until.UTC(), nil
}

func (o *options) run(ctx context.Context, stdout, stderr io.Writer) error {
	since, until, err := o.window()
	if err != nil {
		return err
	}
	if !o.dryRun {
		for _, f := range []struct{ name, value string }{{"--graph", o.graph}, {"--held-back", o.heldBack}, {"--artifacts", o.artifacts}, {"--fixed-costs", o.fixedCosts}} {
			if f.value == "" {
				return usageError{fmt.Errorf("%s is needed, or --dry-run", f.name)}
			}
		}
		if (o.plan == "") == (o.required == "") {
			return usageError{errors.New("give one of --shard-plan and --required")}
		}
	}
	var all []Run
	switch {
	case len(o.runs) > 0 && o.saveRuns != "":
		return usageError{errors.New("--save-runs saves what gh api reads, and --runs reads no GitHub")}
	case len(o.runs) > 0:
		all, err = ReadRunFiles(o.runs)
	case o.saveRuns != "":
		var f *os.File
		if f, err = os.Create(o.saveRuns); err != nil {
			return err
		}
		all, err = FetchRuns(ctx, o.repo, o.workflow, since, until, f, stderr)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	default:
		all, err = FetchRuns(ctx, o.repo, o.workflow, since, until, nil, stderr)
	}
	if err != nil {
		return err
	}
	runs, otherEvent, notCompleted, outside := selectRuns(all, since, until)
	fmt.Fprintf(stdout, "window %s .. %s\n", since.Format(time.RFC3339), until.Format(time.RFC3339))
	fmt.Fprintf(stdout, "read %d runs of %s; kept %d, dropped %d of other events, %d not completed, %d that started outside the window\n", len(all), o.workflow, len(runs), otherEvent, notCompleted, outside)

	dir := o.gitDir
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "bazel-replay", strings.ReplaceAll(o.repo, "/", "-")+".git")
	}
	g, err := openClone(ctx, dir, o.repo, stderr)
	if err != nil {
		return err
	}
	m, err := mapRuns(ctx, g, runs, since)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "main at the window's start: %s (reached %s)\n", m.Base, m.BaseAt.Format(time.RFC3339))
	type count struct{ read, mapped, cancelled, fork, merged int }
	counts := map[string]*count{eventPullRequest: {}, eventMergeGroup: {}}
	for _, r := range runs {
		c := counts[r.Event]
		c.read++
		if r.Mapped {
			c.mapped++
		}
		if r.Cancelled() {
			c.cancelled++
		}
		if r.Fork {
			c.fork++
		}
		if r.Merged {
			c.merged++
		}
	}
	pr, mg := counts[eventPullRequest], counts[eventMergeGroup]
	fmt.Fprintf(stdout, "pull-request runs: %d read, %d mapped to changed files (%d cancelled, %d from forks)\n", pr.read, pr.mapped, pr.cancelled, pr.fork)
	fmt.Fprintf(stdout, "merge-group builds: %d read, %d mapped to changed files (%d cancelled, %d merged)\n", mg.read, mg.mapped, mg.cancelled, mg.merged)
	fmt.Fprintf(stdout, "commits that could not be fetched (GitHub serves them no more, or the fetch failed): %d\n", m.Unfetched)
	if o.dryRun {
		fmt.Fprintln(stdout, "dry run: no graph, build events or fixed costs read, so no run is simulated")
		return nil
	}

	graph, err := ReadGraphFile(o.graph)
	if err != nil {
		return err
	}
	var jobs []Job
	if o.plan != "" {
		jobs, err = ReadShardPlan(o.plan)
	} else {
		var required []requiredTarget
		if required, err = ReadRequired(o.required); err == nil {
			jobs, err = DefaultPlan(required, graph, o.shardsX86, o.shardsArm)
		}
	}
	if err != nil {
		return err
	}
	costs, err := ReadFixedCosts(o.fixedCosts)
	if err != nil {
		return err
	}
	if err := costs.apply(jobs); err != nil {
		return err
	}
	held, err := ReadLabels(o.heldBack)
	if err != nil {
		return err
	}
	times, sizes, logs, read, err := ReadResults(o.artifacts)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "graph: %d rules, %d source files; build events: %d streams, %d test targets timed (%d shards executed in more than one stream keep the longest); %d manifests, %d test targets with output sizes; %d execution logs, %d spawns\n", graph.Rules, graph.SourceFiles, read.Streams, len(times), read.Several, read.Manifests, len(sizes), read.Logs, len(logs.spawns))
	fmt.Fprintf(stdout, "changes job %.0f s; upload %.0f s after a run's end\n", costs.changes(), costs.Upload)
	for _, j := range jobs {
		back := 0
		for _, t := range j.Targets {
			if held[t] {
				back++
			}
		}
		fmt.Fprintf(stdout, "job %s: %s, %d cores, fixed %.0f s, %d targets, %d of them held back on pull requests\n", j.Name, j.Arch, j.Cores, j.Fixed, len(j.Targets), back)
	}
	rp := &Replay{Runs: runs, Graph: graph, Jobs: jobs, HeldBack: held, Times: times, Sizes: sizes, Logs: logs, Changes: costs.changes(), Upload: costs.Upload, Since: since, Until: until}
	res, err := rp.Run()
	if err != nil {
		return err
	}
	unknown := 0
	for t := range held {
		if _, _, ok := graph.Rule(t); !ok {
			unknown++
		}
	}
	fmt.Fprintf(stdout, "held back on pull requests: %d targets (%d the graph does not hold)\n", len(held), unknown)
	res.Print(stdout, graph)
	if o.costOut != "" {
		return writeEstimate(o.costOut, res.Estimate(since, until))
	}
	return nil
}
