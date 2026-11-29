package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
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

// summaryLimit is the most bytes of one step's job summary GitHub keeps (1 MiB), less a margin.
const summaryLimit = 1_000_000

// toolSet is the report's tools, in the summary's order. A test replaces it with fakes.
var toolSet = tools.All

// wholeTree names the tools that read a whole tree: they need the base worktree, and the busy
// limit sheds them.
var wholeTree = map[string]bool{census.Golangci: true, census.Tsc: true, census.Depcruise: true, census.Knip: true}

// pinFiles are the files that hold a tool's pin: a change to one changes what the counts mean,
// so the summary names it.
var pinFiles = []string{
	"tools/quality/internal/tools/golangci.go",
	"tools/quality/internal/tools/sqruff.go",
	"tools/quality/internal/tools/shellcheck.go",
	"tools/quality/npm/package.json",
	"tools/quality/npm/bun.lock",
	".github/ci-images.yaml",
	"bun.lock",
	".github/workflows/ci-job-lint.yaml",
}

// jobMargin is the time the report leaves, inside the job's limit, for the steps after it (the
// upload and the check) and the job's own end.
const jobMargin = 3 * time.Minute

// nowFunc is the clock the job's time left is read by. A test replaces it.
var nowFunc = time.Now

type reportFlags struct {
	base, head, repo, out, summary, tools string
	busyLimit, deadline, jobTimeout       time.Duration
}

func newReport(stdout io.Writer) *cobra.Command {
	var f reportFlags
	cmd := &cobra.Command{
		Use:   "report",
		Short: "Report each linter's new, fixed and unchanged findings between a base and a head",
		Long: "report runs each linter the change selects on the base and on the head, with the head's tool versions and the base's " +
			"configuration, and writes report.json and summary.md. It exits 1 when a tool could not read its input or a path has an " +
			"unknown class, never for a new finding.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			failedRow, err := runReport(cmd.Context(), f, stdout, os.Getenv, http.DefaultClient)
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
	fl.StringVar(&f.out, "out", "", "the directory report.json and summary.md go to (default: a new temporary directory)")
	fl.StringVar(&f.summary, "summary", "", "a file the summary is appended to, such as $GITHUB_STEP_SUMMARY (default: standard output)")
	fl.StringVar(&f.tools, "tools", "", "the tools to run, comma-separated (default: all eight)")
	fl.DurationVar(&f.busyLimit, "busy-limit", 5*time.Minute, "skip the whole-tree tools when this job waited longer than this for its runner")
	fl.DurationVar(&f.deadline, "deadline", 14*time.Minute, "the deadline of the whole report, from its start")
	fl.DurationVar(&f.jobTimeout, "job-timeout", 0, "the job's timeout-minutes: the report ends where it leaves the steps after it 3m (default: none known)")
	return cmd
}

func runReport(ctx context.Context, f reportFlags, stdout io.Writer, getenv func(string) string, client *http.Client) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	// The deadline covers the whole report from here: the git reads, the base worktree's checkout
	// and the queue read as well as the tools. Execute names this cause on each tool it ends.
	passed := fmt.Sprintf("the report's %s deadline passed", shortDuration(f.deadline))
	ctx, cancel := context.WithTimeoutCause(ctx, f.deadline, errors.New(passed))
	defer cancel()
	// A GitHub runner is thrown away after its job, so there the report removes nothing it made
	// and spends none of the step's limit on it.
	onRunner := getenv("GITHUB_ACTIONS") == "true"
	out := f.out
	if out == "" {
		dir, err := os.MkdirTemp("", "quality-report-")
		if err != nil {
			return false, err
		}
		out = dir
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(filepath.Join(out, "summary.md"), []byte(placeholder), 0o644); err != nil {
		return false, err
	}
	repo, err := repoDir(f.repo)
	if err != nil {
		return false, err
	}
	head, err := revParse(ctx, repo, f.head)
	if err != nil {
		return false, err
	}
	base := f.base
	if base == "" {
		if base, err = firstParent(ctx, repo, head); err != nil {
			return false, err
		}
	}
	if err := ensureCommit(ctx, repo, base); err != nil {
		return false, err
	}
	if base, err = revParse(ctx, repo, base); err != nil {
		return false, err
	}
	temp, err := os.MkdirTemp("", "quality-run-")
	if err != nil {
		return false, err
	}
	if !onRunner {
		defer func() {
			if err := os.RemoveAll(temp); err != nil {
				log.Printf("quality: remove report directory %s: %v", temp, err)
			}
		}()
	}

	// The head side is the work tree when it is checked out at the head, as in CI; else a
	// worktree of its own.
	headRoot := repo
	if current, err := revParse(ctx, repo, "HEAD"); err != nil || current != head {
		headRoot = filepath.Join(temp, "head")
		if err := gitx.AddWorktree(ctx, repo, head, headRoot); err != nil {
			return false, err
		}
		if !onRunner {
			defer func() {
				if err := gitx.RemoveWorktree(repo, headRoot); err != nil {
					log.Printf("quality: remove head worktree %s: %v", headRoot, err)
				}
			}()
		}
	}
	c, err := census.Check(headRoot)
	if err != nil {
		return false, err
	}
	changes, err := gitx.Changes(repo, base, head)
	if err != nil {
		return false, err
	}
	env, err := run.NewEnv(repo, base, head, temp, run.DefaultCache())
	if err != nil {
		return false, err
	}
	env.HeadRoot = headRoot
	all, err := chosenTools(f.tools)
	if err != nil {
		return false, err
	}
	unreadClasses, err := unread(env, changes)
	if err != nil {
		return false, err
	}
	r := report.Report{
		Schema:         report.Schema,
		Base:           base,
		Head:           head,
		PullRequest:    pullRequest(getenv("GITHUB_EVENT_PATH")),
		Census:         c,
		ChangedPins:    changedOf(changes, func(p string) bool { return slices.Contains(pinFiles, p) }),
		ChangedConfigs: changedOf(changes, isConfig(all)),
		Unread:         unreadClasses,
	}
	selected := map[string]bool{}
	for _, t := range all {
		b, h, whole, err := run.Select(t, env, changes)
		if err != nil {
			return false, fmt.Errorf("%s: %v", t.Name(), err)
		}
		selected[t.Name()] = len(b) > 0 || len(h) > 0 || whole
	}
	skipped := map[string]string{}
	if anySelected(selected) {
		if q, ok := busy.FromEnv(getenv); ok {
			job, err := busy.Read(ctx, client, q)
			if err != nil {
				r.Notes = append(r.Notes, fmt.Sprintf("queue wait unknown: %v", err))
			} else {
				if wait := job.Wait(); wait > f.busyLimit {
					for _, t := range all {
						if wholeTree[t.Name()] && selected[t.Name()] {
							skipped[t.Name()] = fmt.Sprintf("lint waited %s for a runner, above the %s limit", shortDuration(wait.Round(time.Second)), shortDuration(f.busyLimit))
						}
					}
				}
				if f.jobTimeout > 0 {
					var stop context.CancelFunc
					var note string
					ctx, stop, note = jobDeadline(ctx, job.Started, f.jobTimeout)
					defer stop()
					if note != "" {
						r.Notes = append(r.Notes, note)
					}
				}
			}
		}
		needBase := false
		for _, t := range all {
			needBase = needBase || (wholeTree[t.Name()] && selected[t.Name()] && skipped[t.Name()] == "")
		}
		if needBase && ctx.Err() == nil {
			baseRoot := filepath.Join(temp, "base")
			if err := gitx.AddWorktree(ctx, repo, base, baseRoot); err != nil {
				// With no base worktree, Execute fails each whole-tree tool ("no base worktree"),
				// and the other tools still run.
				r.Notes = append(r.Notes, fmt.Sprintf("the base worktree could not be made: %v", err))
			} else {
				env.BaseRoot = baseRoot
				if !onRunner {
					defer func() {
						if err := gitx.RemoveWorktree(repo, baseRoot); err != nil {
							log.Printf("quality: remove base worktree %s: %v", baseRoot, err)
						}
					}()
				}
			}
		}
	}
	for _, t := range all {
		switch {
		case skipped[t.Name()] != "":
			r.Rows = append(r.Rows, run.Row{Tool: t.Name(), Status: run.StatusSkipped, Reason: skipped[t.Name()]})
		case selected[t.Name()] && ctx.Err() != nil:
			r.Rows = append(r.Rows, run.Row{Tool: t.Name(), Status: run.StatusFailed, Reason: context.Cause(ctx).Error()})
		default:
			r.Rows = append(r.Rows, run.Execute(ctx, t, env, changes))
		}
	}
	if err := report.WriteJSON(filepath.Join(out, "report.json"), r); err != nil {
		return false, err
	}
	summary := report.Markdown(r, summaryLimit)
	if err := os.WriteFile(filepath.Join(out, "summary.md"), []byte(summary), 0o644); err != nil {
		return false, err
	}
	// The post step reads the check's conclusion here; a report that never wrote it (one its step
	// limit ended) is posted as failure.
	conclusion := "success"
	switch {
	case report.Failed(r):
		conclusion = "failure"
	case report.Partial(r):
		conclusion = "neutral"
	}
	if err := os.WriteFile(filepath.Join(out, "conclusion"), []byte(conclusion+"\n"), 0o644); err != nil {
		return false, err
	}
	p := textout.Printer{W: stdout}
	if f.summary == "" {
		p.Printf("%s", summary)
	} else {
		file, err := os.OpenFile(f.summary, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return false, err
		}
		_, werr := file.WriteString(summary)
		if cerr := file.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return false, werr
		}
	}
	if f.out == "" {
		p.Printf("\nreport.json and summary.md are in %s\n", out)
	}
	if p.Err != nil {
		return false, fmt.Errorf("write report summary: %w", p.Err)
	}
	return report.Failed(r), nil
}

func chosenTools(list string) ([]run.Tool, error) {
	all := toolSet()
	if list == "" {
		return all, nil
	}
	var chosen []run.Tool
	for _, name := range strings.Split(list, ",") {
		name = strings.TrimSpace(name)
		i := slices.IndexFunc(all, func(t run.Tool) bool { return t.Name() == name })
		if i < 0 {
			return nil, usageError{fmt.Errorf("--tools names %q, which is none of %s", name, strings.Join(census.ToolNames, ", "))}
		}
		chosen = append(chosen, all[i])
	}
	return chosen, nil
}

func anySelected(selected map[string]bool) bool {
	for _, s := range selected {
		if s {
			return true
		}
	}
	return false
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

// isConfig says whether a path is a tool's configuration file, a tsconfig, or the census
// (.gitattributes), whose edit can move a changed file out of a tool's class.
func isConfig(all []run.Tool) func(string) bool {
	return func(p string) bool {
		if p == ".gitattributes" {
			return true
		}
		if ok, _ := path.Match("tsconfig*.json", path.Base(p)); ok {
			return true
		}
		for _, t := range all {
			if slices.Contains(t.Configs(), p) {
				return true
			}
		}
		return false
	}
}

// unread lists each class of a changed path that no tool reads, as "class: reason". Each side's
// paths are classed in one batch: a change against the empty tree adds every tracked path.
func unread(env run.Env, changes []gitx.Change) ([]string, error) {
	paths := map[string][]string{}
	for _, ch := range changes {
		side := "head"
		if ch.Status == 'D' {
			side = "base"
		}
		paths[side] = append(paths[side], ch.Path)
	}
	var out []string
	for _, side := range []string{"base", "head"} {
		if len(paths[side]) == 0 {
			continue
		}
		classes, err := env.Classes(side, paths[side])
		if err != nil {
			return nil, err
		}
		for _, p := range paths[side] {
			class, ok := census.Lookup(classes[p])
			if !ok || len(class.Tools) > 0 {
				continue
			}
			if line := class.Name + ": " + class.Reason; !slices.Contains(out, line) {
				out = append(out, line)
			}
		}
	}
	slices.Sort(out)
	return out, nil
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

func revParse(ctx context.Context, repo, rev string) (string, error) {
	out, err := gitOut(ctx, repo, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("no commit %s in %s: %v", rev, repo, err)
	}
	return strings.TrimSpace(out), nil
}

// firstParent reads head's first parent from its commit object, as a pull request run's merge
// commit has it, and refuses a head with fewer than two parents.
func firstParent(ctx context.Context, repo, head string) (string, error) {
	out, err := gitOut(ctx, repo, "cat-file", "commit", head)
	if err != nil {
		return "", err
	}
	var parents []string
	for _, line := range strings.Split(out, "\n") {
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

// ensureCommit fetches rev from origin, one commit deep and without blobs, when the clone lacks
// it, as a one-commit checkout does.
func ensureCommit(ctx context.Context, repo, rev string) error {
	if _, err := gitOut(ctx, repo, "cat-file", "-e", rev+"^{commit}"); err == nil {
		return nil
	}
	if _, err := gitOut(ctx, repo, "fetch", "--no-tags", "--depth=1", "--filter=blob:none", "origin", rev); err != nil {
		return fmt.Errorf("the base %s is not in this clone, and fetching it failed: %v", rev, err)
	}
	return nil
}

func gitOut(ctx context.Context, repo string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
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
