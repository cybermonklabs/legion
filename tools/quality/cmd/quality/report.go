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

type reportFlags struct {
	base, head, repo, out, summary, tools string
	busyLimit, deadline                   time.Duration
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
	fl.DurationVar(&f.deadline, "deadline", 14*time.Minute, "the deadline of all the tools together")
	return cmd
}

func runReport(ctx context.Context, f reportFlags, stdout io.Writer, getenv func(string) string, client *http.Client) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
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
	defer func() {
		if err := os.RemoveAll(temp); err != nil {
			log.Printf("quality: remove report directory %s: %v", temp, err)
		}
	}()

	// The head side is the work tree when it is checked out at the head, as in CI; else a
	// worktree of its own.
	headRoot := repo
	if current, err := revParse(ctx, repo, "HEAD"); err != nil || current != head {
		headRoot = filepath.Join(temp, "head")
		if err := gitx.AddWorktree(repo, head, headRoot); err != nil {
			return false, err
		}
		defer func() {
			if err := gitx.RemoveWorktree(repo, headRoot); err != nil {
				log.Printf("quality: remove head worktree %s: %v", headRoot, err)
			}
		}()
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
	r := report.Report{
		Schema:         report.Schema,
		Base:           base,
		Head:           head,
		PullRequest:    pullRequest(getenv("GITHUB_EVENT_PATH")),
		Census:         c,
		ChangedPins:    changedOf(changes, func(p string) bool { return slices.Contains(pinFiles, p) }),
		ChangedConfigs: changedOf(changes, isConfig(all)),
		Unread:         unread(env, changes),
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
			wait, err := busy.Wait(ctx, client, q)
			switch {
			case err != nil:
				r.Notes = append(r.Notes, fmt.Sprintf("queue wait unknown: %v", err))
			case wait > f.busyLimit:
				for _, t := range all {
					if wholeTree[t.Name()] && selected[t.Name()] {
						skipped[t.Name()] = fmt.Sprintf("lint waited %s for a runner, above the %s limit", shortDuration(wait.Round(time.Second)), shortDuration(f.busyLimit))
					}
				}
			}
		}
		needBase := false
		for _, t := range all {
			needBase = needBase || (wholeTree[t.Name()] && selected[t.Name()] && skipped[t.Name()] == "")
		}
		if needBase {
			env.BaseRoot = filepath.Join(temp, "base")
			if err := gitx.AddWorktree(repo, base, env.BaseRoot); err != nil {
				return false, err
			}
			defer func() {
				if err := gitx.RemoveWorktree(repo, env.BaseRoot); err != nil {
					log.Printf("quality: remove base worktree %s: %v", env.BaseRoot, err)
				}
			}()
		}
	}
	passed := fmt.Sprintf("the report's %s deadline passed", shortDuration(f.deadline))
	// Execute names this cause on each tool the deadline ends.
	deadlineCtx, cancel := context.WithTimeoutCause(ctx, f.deadline, errors.New(passed))
	defer cancel()
	for _, t := range all {
		switch {
		case skipped[t.Name()] != "":
			r.Rows = append(r.Rows, run.Row{Tool: t.Name(), Status: run.StatusSkipped, Reason: skipped[t.Name()]})
		case selected[t.Name()] && deadlineCtx.Err() != nil:
			r.Rows = append(r.Rows, run.Row{Tool: t.Name(), Status: run.StatusFailed, Reason: passed})
		default:
			r.Rows = append(r.Rows, run.Execute(deadlineCtx, t, env, changes))
		}
	}
	if err := report.WriteJSON(filepath.Join(out, "report.json"), r); err != nil {
		return false, err
	}
	summary := report.Markdown(r, summaryLimit)
	if err := os.WriteFile(filepath.Join(out, "summary.md"), []byte(summary), 0o644); err != nil {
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

// isConfig says whether a path is a tool's configuration file or a tsconfig.
func isConfig(all []run.Tool) func(string) bool {
	return func(p string) bool {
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

// unread lists each class of a changed path that no tool reads, as "class: reason".
func unread(env run.Env, changes []gitx.Change) []string {
	var out []string
	for _, ch := range changes {
		side := "head"
		if ch.Status == 'D' {
			side = "base"
		}
		class, ok := census.Lookup(env.ClassOf(side, ch.Path))
		if !ok || len(class.Tools) > 0 {
			continue
		}
		if line := class.Name + ": " + class.Reason; !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	slices.Sort(out)
	return out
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
