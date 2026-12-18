package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/quality/internal/busy"
	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/report"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/textout"
	"github.com/sjawhar/legion/tools/quality/internal/tools"
)

// placeholder is the summary the report writes before anything else, so the step that posts the
// check has a summary when the report step times out.
const placeholder = "The report did not finish.\n"

// toolSet is the report's tools, in the summary's order. A test replaces it with fakes.
var toolSet = tools.All

// jobMargin is the time the report leaves, inside the job's limit, for the steps after it (the
// upload and the check) and the job's own end.
const jobMargin = 3 * time.Minute

// reportCleanupTimeout is one shared grace for deferred worktree removals after the report's
// context ends. An expired removal then uses the command helper's session and pipe bounds.
const reportCleanupTimeout = 3 * time.Second

// nowFunc is the clock the job's time left is read by. A test replaces it.
var nowFunc = time.Now

// workerStart is the job's start read from its Runner.Worker process, for when the job's record
// cannot be read. A test replaces it.
var workerStart = func() (time.Time, error) { return busy.WorkerStart("/proc", os.Getpid()) }

type reportFlags struct {
	base, head, repo, out, summary, tools string
	deadline, jobTimeout                  time.Duration
}

func newReport(stdout io.Writer) *cobra.Command {
	var f reportFlags
	cmd := &cobra.Command{
		Use:   "report",
		Short: "Report each linter's new, fixed and unchanged findings between a base and a head",
		Long: "report runs each linter the change selects on the base and on the head, with the head's tool versions and the base's " +
			"configuration, and writes report.json, summary.md, check-summary.md and conclusion. It exits 1 when the head adds a finding " +
			"its base does not have, when a tool could not read its input, ran past its deadline, ran at a version other than its pin or " +
			"could not run (the job's start is unknown), or when a path has no class or one the census table does not hold; a finding " +
			"the base already has never makes it exit 1. The conclusion is failure when it exits 1, neutral for a PARTIAL row (a tool " +
			"that did not read all of the change) that found nothing new, and success otherwise.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			// The read of the job's record alone needs the token: it is read here and taken out of this process's
			// environment, so no tool, git or docker process the report starts inherits it.
			token := os.Getenv("GH_TOKEN")
			if err := os.Unsetenv("GH_TOKEN"); err != nil {
				return err
			}
			getenv := func(k string) string {
				if k == "GH_TOKEN" {
					return token
				}
				return os.Getenv(k)
			}
			failedRow, err := runReport(cmd.Context(), f, stdout, getenv, http.DefaultClient)
			if err != nil {
				return err
			}
			if failedRow {
				return failed{}
			}
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.base, "base", "", "the base commit (default: the first parent of the head, which must be a merge commit)")
	fl.StringVar(&f.head, "head", "HEAD", "the head commit")
	fl.StringVar(&f.repo, "repo", "", "the repository's root (default: the root of the working directory's repository)")
	fl.StringVar(&f.out, "out", "", "the directory report.json, summary.md, check-summary.md and conclusion go to (default: a new temporary directory)")
	fl.StringVar(&f.summary, "summary", "", "a file the summary is appended to, such as $GITHUB_STEP_SUMMARY (default: standard output)")
	fl.StringVar(&f.tools, "tools", "", "the tools to run, comma-separated (default: every tool of the report)")
	fl.DurationVar(&f.deadline, "deadline", 14*time.Minute, "the deadline of the whole report, from its start")
	fl.DurationVar(&f.jobTimeout, "job-timeout", 0, "the job's timeout-minutes: the report ends where it leaves the steps after it 3m (default: none known)")
	return cmd
}

// runReport runs the report in its phases: the output directory, the two commits, the head's
// tree, what the change is and selects, the job's limits, the base worktree, the rows and the
// outputs. It returns whether the report failed (report.Failed).
func runReport(ctx context.Context, f reportFlags, stdout io.Writer, getenv func(string) string, client *http.Client) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	// The deadline covers the whole report from here: the git reads, the base worktree's checkout
	// and the read of the job's record as well as the tools. Execute names this cause on each tool it ends.
	passed := fmt.Sprintf("the report's %s deadline passed", shortDuration(f.deadline))
	ctx, cancel := context.WithTimeoutCause(ctx, f.deadline, errors.New(passed))
	defer cancel()
	// A GitHub runner is thrown away after its job, so there the report removes nothing it made
	// and spends none of the step's limit on it.
	cleanup := &cleanups{skip: getenv("GITHUB_ACTIONS") == "true"}
	var stop context.CancelFunc
	var stopCancel func() bool
	// Observe the final report/job context and keep it and its cancellation link live until
	// worktree removal finishes. Early returns before jobLimits have neither stop function.
	defer func() {
		cleanup.run(ctx)
		if stopCancel != nil {
			stopCancel()
		}
		if stop != nil {
			stop()
		}
	}()

	out, err := outputDir(f.out)
	if err != nil {
		return false, err
	}
	repo, base, head, err := commits(ctx, f)
	if err != nil {
		return false, err
	}
	temp, err := os.MkdirTemp("", "quality-run-")
	if err != nil {
		return false, err
	}
	// The head and base worktrees are made in temp, and each tool reads a side from its absolute
	// root (run.Side); under a relative TMPDIR, os.MkdirTemp returns a relative path.
	if temp, err = filepath.Abs(temp); err != nil {
		return false, err
	}
	cleanup.add("report directory "+temp, func(context.Context) error { return os.RemoveAll(temp) })
	headRoot, err := headTree(ctx, repo, head, temp, cleanup)
	if err != nil {
		return false, err
	}
	all, err := chosenTools(f.tools)
	if err != nil {
		return false, err
	}
	env, changes, r, err := readChange(ctx, repo, base, head, headRoot, temp, all, getenv)
	if err != nil {
		return false, err
	}
	selected, err := selectTools(all, env, changes)
	if err != nil {
		return false, err
	}
	skipped := map[string]string{}
	if slices.ContainsFunc(all, func(t run.Tool) bool { return selected[t.Name()] }) {
		var notes []string
		ctx, stop, skipped, notes = jobLimits(ctx, f.jobTimeout, getenv, client, all, selected)
		// Env's memoized Git reads own the original report context. End it when the job's
		// narrower context ends too; that context keeps its own deadline status and cause.
		stopCancel = context.AfterFunc(ctx, cancel)
		r.Notes = append(r.Notes, notes...)
		if note := baseTree(ctx, &env, all, selected, skipped, temp, cleanup); note != "" {
			r.Notes = append(r.Notes, note)
		}
	}
	r.Rows = rows(ctx, all, selected, skipped, env, changes)
	if err := writeOutputs(out, f, r, stdout); err != nil {
		return false, err
	}
	return report.Failed(r), nil
}

// cleanups removes what the report made, the last made first, logging a removal that fails.
// Removals follow the report's context with one shared cancellation grace; on a runner none run.
type cleanups struct {
	skip bool
	list []func(context.Context)
}

func (c *cleanups) add(what string, remove func(context.Context) error) {
	if c.skip {
		return
	}
	c.list = append(c.list, func(ctx context.Context) {
		if err := remove(ctx); err != nil {
			if cause := context.Cause(ctx); cause != nil {
				log.Printf("quality: remove %s: %v (%v)", what, err, cause)
			} else {
				log.Printf("quality: remove %s: %v", what, err)
			}
		}
	})
}

func (c *cleanups) run(ctx context.Context) {
	if len(c.list) == 0 {
		return
	}
	cleanupCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(stopped)
		timer := time.NewTimer(reportCleanupTimeout)
		defer timer.Stop()
		select {
		case <-timer.C:
			cancel(fmt.Errorf("the %v cleanup grace after cancellation passed: %w", reportCleanupTimeout, context.DeadlineExceeded))
		case <-cleanupCtx.Done():
		}
	})
	defer func() {
		// Wake a running grace timer before joining it; AfterFunc's stop does not wait.
		cancel(context.Canceled)
		if !stop() {
			<-stopped
		}
	}()
	for i := len(c.list) - 1; i >= 0; i-- {
		c.list[i](cleanupCtx)
	}
}

// outputDir makes the report's output directory (a new temporary one for "") and writes the
// unfinished placeholder into both summaries.
func outputDir(out string) (string, error) {
	if out == "" {
		dir, err := os.MkdirTemp("", "quality-report-")
		if err != nil {
			return "", err
		}
		out = dir
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return "", err
	}
	for _, name := range []string{"summary.md", "check-summary.md"} {
		if err := os.WriteFile(filepath.Join(out, name), []byte(placeholder), 0o644); err != nil {
			return "", err
		}
	}
	return out, nil
}

// commits resolves the repository and the two commits: the head, and the base (by default the
// head's first parent, which must be a merge commit), which the clone must hold.
func commits(ctx context.Context, f reportFlags) (repo, base, head string, err error) {
	if repo, err = repoDir(ctx, f.repo); err != nil {
		return "", "", "", err
	}
	if head, err = gitx.Commit(ctx, repo, f.head); err != nil {
		return "", "", "", err
	}
	base = f.base
	if base == "" {
		if base, err = firstParent(ctx, repo, head); err != nil {
			return "", "", "", err
		}
	}
	if err := requireCommit(ctx, repo, base); err != nil {
		return "", "", "", err
	}
	if base, err = gitx.Commit(ctx, repo, base); err != nil {
		return "", "", "", err
	}
	return repo, base, head, nil
}

// headTree is the head side's tree: the work tree when it is checked out at the head, as in CI;
// else a worktree of its own under temp.
func headTree(ctx context.Context, repo, head, temp string, cleanup *cleanups) (string, error) {
	if current, err := gitx.Commit(ctx, repo, "HEAD"); err == nil && current == head {
		return repo, nil
	}
	root := filepath.Join(temp, "head")
	if err := gitx.AddWorktree(ctx, repo, head, root); err != nil {
		return "", err
	}
	cleanup.add("head worktree "+root, func(ctx context.Context) error { return gitx.RemoveWorktree(ctx, repo, root) })
	return root, nil
}

// readChange reads what the change is: the census of the head's tree, the changed paths, the Env
// the tools read, and the report's opening fields.
func readChange(ctx context.Context, repo, base, head, headRoot, temp string, all []run.Tool, getenv func(string) string) (run.Env, []gitx.Change, report.Report, error) {
	c, err := census.Check(ctx, headRoot)
	if err != nil {
		return run.Env{}, nil, report.Report{}, err
	}
	changes, err := gitx.Changes(ctx, repo, base, head)
	if err != nil {
		return run.Env{}, nil, report.Report{}, err
	}
	env, err := run.NewEnv(ctx, repo, base, head, temp, run.DefaultCache())
	if err != nil {
		return run.Env{}, nil, report.Report{}, err
	}
	env.HeadRoot = headRoot
	unread, err := report.Unread(env, changes)
	if err != nil {
		return run.Env{}, nil, report.Report{}, err
	}
	return env, changes, report.Report{
		Schema:         report.Schema,
		Base:           base,
		Head:           head,
		PullRequest:    pullRequest(getenv("GITHUB_EVENT_PATH")),
		Census:         c,
		CensusChanged:  len(changedOf(changes, func(p string) bool { return p == ".gitattributes" })) > 0,
		ChangedPins:    changedOf(changes, tools.PinFile),
		ChangedConfigs: changedOf(changes, isConfig(all)),
		Unread:         unread,
	}, nil
}

// selectTools is whether the change selects each tool (run.Select), asked of every tool before any
// installs anything.
func selectTools(all []run.Tool, env run.Env, changes []gitx.Change) (map[string]bool, error) {
	selected := map[string]bool{}
	for _, t := range all {
		b, h, whole, err := run.Select(t, env, changes)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", t.Name(), err)
		}
		selected[t.Name()] = len(b) > 0 || len(h) > 0 || whole
	}
	return selected, nil
}

// jobLimits narrows the report's ctx, under a job limit of jobTimeout, to where that limit leaves
// the steps after it jobMargin. The limit counts from the job's start: the record's started_at,
// else the start of the step's Runner.Worker process (busy.WorkerStart). With neither, nothing
// keeps a late job inside its limit, so the selected whole-tree tools (tools.WholeTree) do not run.
// How long the job waited for its runner sheds nothing: that wait says how full the shared pool
// was, not anything about the change. With no job limit it reads nothing. It returns the narrowed
// ctx, its stop, each skipped tool's reason and the notes for the summary.
func jobLimits(ctx context.Context, jobTimeout time.Duration, getenv func(string) string, client *http.Client, all []run.Tool, selected map[string]bool) (context.Context, context.CancelFunc, map[string]string, []string) {
	skipped := map[string]string{}
	var notes []string
	if jobTimeout <= 0 {
		return ctx, func() {}, skipped, notes
	}
	var started time.Time
	if q, ok := busy.FromEnv(getenv); ok {
		var err error
		if started, err = busy.Read(ctx, client, q); err != nil {
			notes = append(notes, fmt.Sprintf("job record unknown: %v", err))
		}
	}
	if started.IsZero() {
		var err error
		if started, err = workerStart(); err != nil {
			notes = append(notes, fmt.Sprintf("the job's start is unknown (%v): nothing keeps the report inside the job's %s limit", err, shortDuration(jobTimeout)))
			for _, t := range all {
				if tools.WholeTree(t.Name()) && selected[t.Name()] {
					skipped[t.Name()] = "the job's start is unknown, so the time its limit leaves is too"
				}
			}
			return ctx, func() {}, skipped, notes
		}
	}
	narrowed, stop, note := jobDeadline(ctx, started, jobTimeout)
	if note != "" {
		notes = append(notes, note)
	}
	return narrowed, stop, skipped, notes
}

// baseTree makes the base worktree that a selected whole-tree tool that is not skipped reads, and
// sets env.BaseRoot. With no base worktree, Execute fails each whole-tree tool ("no base
// worktree") and the other tools still run, so a worktree that cannot be made is a note, not an
// error.
func baseTree(ctx context.Context, env *run.Env, all []run.Tool, selected map[string]bool, skipped map[string]string, temp string, cleanup *cleanups) string {
	need := slices.ContainsFunc(all, func(t run.Tool) bool {
		return tools.WholeTree(t.Name()) && selected[t.Name()] && skipped[t.Name()] == ""
	})
	if !need || ctx.Err() != nil {
		return ""
	}
	root := filepath.Join(temp, "base")
	if err := gitx.AddWorktree(ctx, env.Repo, env.Base, root); err != nil {
		return fmt.Sprintf("the base worktree could not be made: %v", err)
	}
	env.BaseRoot = root
	cleanup.add("base worktree "+root, func(ctx context.Context) error { return gitx.RemoveWorktree(ctx, env.Repo, root) })
	return ""
}

// rows is each tool's row: FAILED "could not run" with its reason for a tool jobLimits skipped, so
// a tool that never ran fails the report rather than reading as clean; FAILED with ctx's cause
// when the report's deadline ended before it started; else what Execute read. golangci-lint runs
// beside the other tools, which run one after another: it reads only Go, which no other tool
// reads, and golangci-lint followed by tsc ran past the report's deadline in 22 of 162 measured
// reports (.github/ci-notes/ci-job-lint.md, "The quality report"). The Env's memoized reads take a
// lock, and each tool writes only its own files.
func rows(ctx context.Context, all []run.Tool, selected map[string]bool, skipped map[string]string, env run.Env, changes []gitx.Change) []run.Row {
	row := func(t run.Tool) run.Row {
		switch {
		case skipped[t.Name()] != "":
			return run.Row{Tool: t.Name(), Status: run.StatusFailed, Reason: "could not run: " + skipped[t.Name()]}
		case selected[t.Name()] && ctx.Err() != nil:
			return run.Row{Tool: t.Name(), Status: run.StatusFailed, Reason: context.Cause(ctx).Error()}
		}
		return run.Execute(ctx, t, env, changes)
	}
	out := make([]run.Row, len(all))
	var beside sync.WaitGroup
	for i, t := range all {
		if t.Name() == census.Golangci {
			beside.Go(func() { out[i] = row(t) })
			continue
		}
		out[i] = row(t)
	}
	beside.Wait()
	return out
}

// writeOutputs writes report.json, summary.md, check-summary.md and conclusion into out. The post
// step reads check-summary.md and conclusion (a report that never wrote conclusion, one its step
// limit ended, is posted as failure). The step summary also goes to f.summary or stdout.
func writeOutputs(out string, f reportFlags, r report.Report, stdout io.Writer) error {
	if err := report.WriteJSON(filepath.Join(out, "report.json"), r); err != nil {
		return err
	}
	summary, checkSummary := report.Summaries(r)
	if err := os.WriteFile(filepath.Join(out, "summary.md"), []byte(summary), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "check-summary.md"), []byte(checkSummary), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "conclusion"), []byte(report.Conclusion(r)+"\n"), 0o644); err != nil {
		return err
	}
	p := textout.Printer{W: stdout}
	if f.summary == "" {
		p.Printf("%s", summary)
	} else {
		file, err := os.OpenFile(f.summary, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, werr := file.WriteString(summary)
		if cerr := file.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return werr
		}
	}
	if f.out == "" {
		p.Printf("\nreport.json, summary.md, check-summary.md and conclusion are in %s\n", out)
	}
	if p.Err != nil {
		return fmt.Errorf("write report summary: %w", p.Err)
	}
	return nil
}

// chosenTools is the tools --tools names, in the summary's order, or every tool.
func chosenTools(list string) ([]run.Tool, error) {
	all := toolSet()
	if list == "" {
		return all, nil
	}
	named := map[string]bool{}
	for _, name := range strings.Split(list, ",") {
		name = strings.TrimSpace(name)
		if !slices.ContainsFunc(all, func(t run.Tool) bool { return t.Name() == name }) {
			return nil, usageError{fmt.Errorf("--tools names %q, which is none of %s", name, strings.Join(census.ToolNames, ", "))}
		}
		named[name] = true
	}
	return slices.DeleteFunc(slices.Clone(all), func(t run.Tool) bool { return !named[t.Name()] }), nil
}

// changedOf lists the changed paths, either side's, that keep says to.
func changedOf(changes []gitx.Change, keep func(string) bool) []string {
	var out []string
	for _, ch := range changes {
		for _, p := range []string{ch.Path, ch.OldPath} {
			if p != "" && keep(p) && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	slices.Sort(out)
	return out
}

// isConfig says whether a path is a tool's configuration file or a tsconfig.
func isConfig(all []run.Tool) func(string) bool {
	return func(p string) bool {
		if ok, _ := path.Match("tsconfig*.json", path.Base(p)); ok {
			return true
		}
		return slices.ContainsFunc(all, func(t run.Tool) bool { return slices.Contains(t.Configs(), p) })
	}
}

// pullRequest reads the pull request's number from the event payload GitHub Actions writes, 0
// off CI or for another event.
func pullRequest(eventPath string) int {
	if eventPath == "" {
		return 0
	}
	data, err := os.ReadFile(eventPath)
	if err != nil {
		return 0
	}
	var event struct {
		PullRequest struct {
			Number int `json:"number"`
		} `json:"pull_request"`
	}
	if json.Unmarshal(data, &event) != nil {
		return 0
	}
	return event.PullRequest.Number
}

// firstParent reads head's first parent from its commit object, as a pull request run's merge
// commit has it, and refuses a head with fewer than two parents.
func firstParent(ctx context.Context, repo, head string) (string, error) {
	out, err := gitx.Run(ctx, repo, nil, "cat-file", "commit", head)
	if err != nil {
		return "", err
	}
	var parents []string
	for _, line := range strings.Split(string(out), "\n") {
		if line == "" {
			break
		}
		if p, ok := strings.CutPrefix(line, "parent "); ok {
			parents = append(parents, p)
		}
	}
	if len(parents) < 2 {
		return "", fmt.Errorf("the head %s has %d parent(s), not the two of the merge commit a pull request run checks out: name the base with --base", head, len(parents))
	}
	return parents[0], nil
}

// requireCommit refuses rev, naming it, when the clone's own object store lacks it. The report
// fetches nothing: the quality job runs .github/scripts/fetch-main-history.sh after its checkout,
// which leaves HEAD's and main's whole history in it, and a developer's whole clone holds its own
// history. A fetch here with a depth would make such a clone shallow, and one without a depth,
// the lazy fetch a partial clone makes when a read names a commit it lacks among them, would hide
// a job whose history step did not run.
func requireCommit(ctx context.Context, repo, rev string) error {
	if !gitx.HoldsCommit(ctx, repo, rev) {
		return fmt.Errorf("the base %s is not in this clone, and the report fetches nothing: fetch it first (in CI, the job's step that runs .github/scripts/fetch-main-history.sh fetches HEAD's and main's whole history)", rev)
	}
	return nil
}

// jobDeadline narrows ctx to the time the job's limit leaves the report: the job started at
// started and ends at timeout, and the steps after the report keep jobMargin. It returns the note
// that names a deadline it narrowed, or "" where the report's own deadline comes first; with no
// time left, ctx comes back already ended, with a cause that names the job's limit.
func jobDeadline(ctx context.Context, started time.Time, timeout time.Duration) (context.Context, context.CancelFunc, string) {
	left := started.Add(timeout - jobMargin).Sub(nowFunc()).Truncate(time.Second)
	if left <= 0 {
		ended, stop := context.WithCancelCause(ctx)
		stop(fmt.Errorf("the job's %s limit leaves the report no time: it keeps %s for the steps after it", shortDuration(timeout), shortDuration(jobMargin)))
		return ended, func() {}, ""
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Add(left).Before(deadline) {
		return ctx, func() {}, ""
	}
	cause := fmt.Errorf("the report's %s deadline passed, what the job's %s limit leaves less %s", shortDuration(left), shortDuration(timeout), shortDuration(jobMargin))
	narrowed, stop := context.WithTimeoutCause(ctx, left, cause)
	return narrowed, stop, fmt.Sprintf("the report's deadline is %s, what the job's %s limit leaves less %s", shortDuration(left), shortDuration(timeout), shortDuration(jobMargin))
}

// shortDuration writes d as a person writes it: 5m for 5m0s, 1h for 1h0m0s.
func shortDuration(d time.Duration) string {
	s := d.String()
	if t, ok := strings.CutSuffix(s, "m0s"); ok {
		s = t + "m"
	}
	if t, ok := strings.CutSuffix(s, "h0m"); ok {
		s = t + "h"
	}
	return s
}
