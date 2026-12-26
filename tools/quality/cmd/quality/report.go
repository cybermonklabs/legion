package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/build/constraint"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/jobstart"
	"github.com/sjawhar/legion/tools/quality/internal/report"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/textout"
	"github.com/sjawhar/legion/tools/quality/internal/tools"
)

const placeholder = "The report did not finish.\n"

var toolSet = tools.All

const jobMargin = 3 * time.Minute

const reportCleanupTimeout = 3 * time.Second

var nowFunc = time.Now

var workerStart = func() (time.Time, error) { return jobstart.WorkerStart("/proc", os.Getpid()) }

var removeWorktree = gitx.RemoveWorktree

type reportFlags struct {
	base, head, repo, out, summary, tools string
	deadline, jobTimeout                  time.Duration
	goBuildTags                           []string
}

func newReport(stdout io.Writer) *cobra.Command {
	var f reportFlags
	cmd := &cobra.Command{
		Use:   "report",
		Short: "Report each linter's new, fixed and unchanged findings between a base and a head",
		Long: "report runs each linter the change selects on the base and on the head, with the head's tool versions and the base's " +
			"configuration, and writes report.json, summary.md, check-summary.md and conclusion. It exits 1 when a tool could not read its input, ran " +
			"past its deadline, ran at a version other than its pin or could not run (the job's start is unknown, so nothing keeps it " +
			"inside the job's limit), or when a path has no class or one the census table does not " +
			"hold; never for a new finding. The conclusion is failure when it exits 1, neutral for a PARTIAL row (a tool that did " +
			"not read all of the change), and success otherwise.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("go-build-tags") && len(f.goBuildTags) == 0 {
				return usageError{errors.New("--go-build-tags requires at least one Go build tag")}
			}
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
	fl.StringVar(&f.tools, "tools", "", "the tools to run, comma-separated (default: all eight)")
	fl.StringSliceVar(&f.goBuildTags, "go-build-tags", nil, "additional comma-separated Go build tags for a supplemental pass over changed tagged packages; retains the default pass")
	fl.DurationVar(&f.deadline, "deadline", 14*time.Minute, "the deadline of the whole report, from its start")
	fl.DurationVar(&f.jobTimeout, "job-timeout", 0, "the job's timeout-minutes: the report ends where it leaves the steps after it 3m (default: none known)")
	return cmd
}

func runReport(ctx context.Context, f reportFlags, stdout io.Writer, getenv func(string) string, client *http.Client) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(f.goBuildTags) > 0 {
		for _, tag := range f.goBuildTags {
			expr, err := constraint.Parse("//go:build " + tag)
			parsed, ok := expr.(*constraint.TagExpr)
			if err != nil || !ok || parsed.Tag != tag {
				return false, usageError{fmt.Errorf("--go-build-tags names %q, which is not a Go build tag", tag)}
			}
		}
	}
	passed := fmt.Sprintf("the report's %s deadline passed", shortDuration(f.deadline))
	ctx, cancel := context.WithTimeoutCause(ctx, f.deadline, errors.New(passed))
	defer cancel()
	cleanup := &cleanups{skip: getenv("GITHUB_ACTIONS") == "true"}
	var stop context.CancelFunc
	defer func() {
		cleanup.run(ctx)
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
	env.GoBuildTags = slices.Clone(f.goBuildTags)
	selected, err := selectTools(all, env, changes)
	if err != nil {
		return false, err
	}
	skipped := map[string]string{}
	if slices.ContainsFunc(all, func(t run.Tool) bool { return selected[t.Name()] }) {
		var notes []string
		ctx, stop, skipped, notes = jobLimits(ctx, f.jobTimeout, getenv, client, all, selected)
		env.Narrow(ctx)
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
		cancel(context.Canceled)
		if !stop() {
			<-stopped
		}
	}()
	for i := len(c.list) - 1; i >= 0; i-- {
		c.list[i](cleanupCtx)
	}
}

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

func headTree(ctx context.Context, repo, head, temp string, cleanup *cleanups) (string, error) {
	if current, err := gitx.Commit(ctx, repo, "HEAD"); err == nil && current == head {
		return repo, nil
	}
	root := filepath.Join(temp, "head")
	if err := gitx.AddWorktree(ctx, repo, head, root); err != nil {
		return "", err
	}
	cleanup.add("head worktree "+root, func(ctx context.Context) error { return removeWorktree(ctx, repo, root) })
	return root, nil
}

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

func jobLimits(ctx context.Context, jobTimeout time.Duration, getenv func(string) string, client *http.Client, all []run.Tool, selected map[string]bool) (context.Context, context.CancelFunc, map[string]string, []string) {
	skipped := map[string]string{}
	var notes []string
	if jobTimeout <= 0 {
		return ctx, func() {}, skipped, notes
	}
	var started time.Time
	if q, ok := jobstart.FromEnv(getenv); ok {
		var err error
		if started, err = jobstart.Read(ctx, client, q); err != nil {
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
	cleanup.add("base worktree "+root, func(ctx context.Context) error { return removeWorktree(ctx, env.Repo, root) })
	return ""
}

func rows(ctx context.Context, all []run.Tool, selected map[string]bool, skipped map[string]string, env run.Env, changes []gitx.Change) []run.Row {
	var out []run.Row
	for _, t := range all {
		switch {
		case skipped[t.Name()] != "":
			out = append(out, run.Row{Tool: t.Name(), Status: run.StatusFailed, Reason: "could not run: " + skipped[t.Name()]})
		case selected[t.Name()] && ctx.Err() != nil:
			out = append(out, run.Row{Tool: t.Name(), Status: run.StatusFailed, Reason: context.Cause(ctx).Error()})
		default:
			out = append(out, run.Execute(ctx, t, env, changes))
		}
	}
	return out
}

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

func isConfig(all []run.Tool) func(string) bool {
	return func(p string) bool {
		if ok, _ := path.Match("tsconfig*.json", path.Base(p)); ok {
			return true
		}
		return slices.ContainsFunc(all, func(t run.Tool) bool { return slices.Contains(t.Configs(), p) })
	}
}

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

func requireCommit(ctx context.Context, repo, rev string) error {
	if !gitx.HoldsCommit(ctx, repo, rev) {
		return fmt.Errorf("the base %s is not in this clone, and the report fetches nothing: fetch it first", rev)
	}
	return nil
}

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
