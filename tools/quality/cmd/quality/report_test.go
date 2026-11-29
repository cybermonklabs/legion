package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/report"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
	"github.com/sjawhar/legion/tools/quality/internal/tools"
)

type failingOutput struct{ err error }

func (w failingOutput) Write([]byte) (int, error) { return 0, w.err }

func TestCensusCommandExitsOneWhenStdoutFails(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": ".gitattributes quality-class=config\n*.sh quality-class=shell\n",
		"x.sh":           "echo\n",
	})
	writeErr := errors.New("stdout write failed")
	var stderr bytes.Buffer
	code := execute([]string{"census", "--repo", repo}, failingOutput{err: writeErr}, &stderr)
	if code != 1 {
		t.Fatalf("exit %d, want 1; stderr %q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), writeErr.Error()) {
		t.Errorf("stderr %q does not name the write error %v", stderr.String(), writeErr)
	}
}

// fakeTool is a tool of the report whose Run a test decides. With no run set, it finds one
// finding on each file of the side.
type fakeTool struct {
	name    string
	classes []string
	units   []string
	run     func(ctx context.Context, env run.Env, side run.Side, plan run.Plan) (run.Result, error)
}

func (f *fakeTool) Name() string       { return f.name }
func (f *fakeTool) Pin() string        { return "1.0.0" }
func (f *fakeTool) Classes() []string  { return f.classes }
func (f *fakeTool) Triggers() []string { return nil }
func (f *fakeTool) Configs() []string  { return nil }
func (f *fakeTool) Plan(_ context.Context, _ run.Env, _, _ []string, whole bool) (run.Plan, error) {
	return run.Plan{Units: f.units, Whole: whole}, nil
}
func (f *fakeTool) Run(ctx context.Context, env run.Env, side run.Side, plan run.Plan) (run.Result, error) {
	if f.run != nil {
		return f.run(ctx, env, side, plan)
	}
	res := run.Result{Version: "1.0.0", Inputs: max(len(side.Files), len(plan.Units))}
	for _, p := range side.Files {
		res.Findings = append(res.Findings, diag.Finding{Tool: f.name, Rule: "R1", Path: p, Line: 1, Message: "planted"})
	}
	return res, nil
}

// useTools makes the report run tools in place of the real eight for one test.
func useTools(t *testing.T, ts ...run.Tool) {
	t.Helper()
	saved := toolSet
	toolSet = func() []run.Tool { return ts }
	t.Cleanup(func() { toolSet = saved })
	t.Setenv("QUALITY_CACHE", t.TempDir())
}

const testCensus = ".gitattributes quality-class=config\n*.md quality-class=markdown\n*.txt quality-class=text\n*.go quality-class=go\n*.yaml quality-class=yaml\n*.sh quality-class=shell\n"

// mergeRepo makes a repository whose HEAD merges a branch holding change into main, as a pull
// request run's checkout does, and returns it with main's tip (the merge's first parent).
func mergeRepo(t *testing.T, change map[string]string) (repo, base string) {
	t.Helper()
	repo = testgit.Init(t, map[string]string{".gitattributes": testCensus, "README.md": "# r\n"})
	base = testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Git(t, repo, "checkout", "-q", "-b", "feature")
	testgit.Commit(t, repo, change, nil, "change")
	testgit.Git(t, repo, "checkout", "-q", "main")
	testgit.Git(t, repo, "merge", "-q", "--no-ff", "-m", "merge", "feature")
	return repo, base
}

func noEnv(string) string { return "" }

func reportIn(t *testing.T, repo string, f reportFlags, getenv func(string) string, client *http.Client) (bool, string, report.Report, error) {
	t.Helper()
	f.repo = repo
	if f.out == "" {
		f.out = t.TempDir()
	}
	if f.head == "" {
		f.head = "HEAD"
	}
	if f.deadline == 0 {
		f.deadline = time.Minute
	}
	if f.busyLimit == 0 {
		f.busyLimit = 5 * time.Minute
	}
	var stdout bytes.Buffer
	failedRow, err := runReport(context.Background(), f, &stdout, getenv, client)
	var r report.Report
	if data, readErr := os.ReadFile(filepath.Join(f.out, "report.json")); readErr == nil {
		if err := json.Unmarshal(data, &r); err != nil {
			t.Fatal(err)
		}
	}
	return failedRow, stdout.String(), r, err
}

func rowOf(t *testing.T, r report.Report, tool string) run.Row {
	t.Helper()
	for _, row := range r.Rows {
		if row.Tool == tool {
			return row
		}
	}
	t.Fatalf("the report has no row for %s: %+v", tool, r.Rows)
	return run.Row{}
}

func TestReportWithNoToolSelectedInstallsNothing(t *testing.T) {
	refuse := func(context.Context, run.Env, run.Side, run.Plan) (run.Result, error) {
		t.Error("a tool ran although the change selects none")
		return run.Result{}, nil
	}
	useTools(t, &fakeTool{name: census.ShellCheck, classes: []string{"shell"}, run: refuse})
	repo, _ := mergeRepo(t, map[string]string{"notes.txt": "a\n"})
	failedRow, _, r, err := reportIn(t, repo, reportFlags{}, noEnv, nil)
	if err != nil || failedRow {
		t.Fatalf("failed %v, err %v", failedRow, err)
	}
	row := rowOf(t, r, census.ShellCheck)
	if row.Status != run.StatusNotApplicable || !strings.Contains(row.Reason, "shell") {
		t.Fatalf("row %+v, want not applicable naming the class shell", row)
	}
	if !slices.ContainsFunc(r.Unread, func(s string) bool { return strings.HasPrefix(s, "text: ") }) {
		t.Fatalf("Unread %v does not name the class text, which no tool reads", r.Unread)
	}
}

func TestReportReadsTheBaseFromTheMergeCommit(t *testing.T) {
	useTools(t, &fakeTool{name: census.ShellCheck, classes: []string{"shell"}})
	repo, base := mergeRepo(t, map[string]string{"a.sh": "echo\n"})
	_, _, r, err := reportIn(t, repo, reportFlags{}, noEnv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.Base != base {
		t.Fatalf("Base %s, want the merge's first parent %s", r.Base, base)
	}
	if row := rowOf(t, r, census.ShellCheck); row.Status != run.StatusRan || len(row.Delta.New) != 1 {
		t.Fatalf("row %+v, want ran with one new finding", row)
	}
}

func TestReportRefusesAHeadWithOneParentWithoutBase(t *testing.T) {
	useTools(t, &fakeTool{name: census.ShellCheck, classes: []string{"shell"}})
	repo := testgit.Init(t, map[string]string{".gitattributes": testCensus, "a.sh": "echo\n"})
	_, _, _, err := reportIn(t, repo, reportFlags{}, noEnv, nil)
	if err == nil || !strings.Contains(err.Error(), "--base") {
		t.Fatalf("err = %v, want a refusal that names --base", err)
	}
}

func TestReportExitsOneOnAFailedRow(t *testing.T) {
	unreadable := func(context.Context, run.Env, run.Side, run.Plan) (run.Result, error) {
		return run.Result{}, &run.Unreadable{Reason: "planted: cannot read"}
	}
	useTools(t, &fakeTool{name: census.ShellCheck, classes: []string{"shell"}, run: unreadable})
	repo, _ := mergeRepo(t, map[string]string{"a.sh": "echo\n"})
	code, stdout, stderr := runQuality(t, "report", "--repo", repo, "--out", t.TempDir())
	if code != 1 {
		t.Fatalf("exit %d, want 1; stdout %q stderr %q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "planted: cannot read") {
		t.Fatalf("summary %q does not name the reason", stdout)
	}
}

// TestReportWritesTheChecksConclusion: the post step reads conclusion beside summary.md: success,
// neutral for a PARTIAL row (not clean, not failed, exit 0), failure for a FAILED one.
func TestReportWritesTheChecksConclusion(t *testing.T) {
	partial := func(_ context.Context, _ run.Env, side run.Side, _ run.Plan) (run.Result, error) {
		return run.Result{Version: "1.0.0", Inputs: len(side.Files), Unread: []string{"b.sh"}}, nil
	}
	unreadable := func(context.Context, run.Env, run.Side, run.Plan) (run.Result, error) {
		return run.Result{}, &run.Unreadable{Reason: "planted: cannot read"}
	}
	for _, c := range []struct {
		name string
		run  func(context.Context, run.Env, run.Side, run.Plan) (run.Result, error)
		code int
		want string
	}{{"clean", nil, 0, "success"}, {"partial", partial, 0, "neutral"}, {"failed", unreadable, 1, "failure"}} {
		t.Run(c.name, func(t *testing.T) {
			useTools(t, &fakeTool{name: census.ShellCheck, classes: []string{"shell"}, run: c.run})
			repo, _ := mergeRepo(t, map[string]string{"a.sh": "echo\n"})
			out := t.TempDir()
			code, stdout, stderr := runQuality(t, "report", "--repo", repo, "--out", out)
			if code != c.code {
				t.Fatalf("exit %d, want %d; stdout %q stderr %q", code, c.code, stdout, stderr)
			}
			got, err := os.ReadFile(filepath.Join(out, "conclusion"))
			if err != nil || string(got) != c.want+"\n" {
				t.Fatalf("conclusion = %q (%v), want %q", got, err, c.want)
			}
		})
	}
}

func TestReportWritesJSONAndSummary(t *testing.T) {
	useTools(t, &fakeTool{name: census.ShellCheck, classes: []string{"shell"}}, &fakeTool{name: census.Ryl, classes: []string{"yaml"}})
	repo, _ := mergeRepo(t, map[string]string{"a.sh": "echo\n"})
	out := t.TempDir()
	summaryFile := filepath.Join(t.TempDir(), "step-summary.md")
	failedRow, stdout, r, err := reportIn(t, repo, reportFlags{out: out, summary: summaryFile}, noEnv, nil)
	if err != nil || failedRow {
		t.Fatalf("failed %v, err %v", failedRow, err)
	}
	if r.Schema != report.Schema || len(r.Rows) != 2 || r.Census.Tracked != 3 {
		t.Fatalf("report.json %+v", r)
	}
	summary, err := os.ReadFile(filepath.Join(out, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	appended, err := os.ReadFile(summaryFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(summary) != string(appended) || !strings.Contains(string(summary), "Quality report") {
		t.Fatalf("summary.md %q and the step summary %q differ, or lack the heading", summary, appended)
	}
	if stdout != "" {
		t.Fatalf("stdout %q, want nothing when --summary and --out are given", stdout)
	}
}

func TestReportWritesThePlaceholderSummaryFirst(t *testing.T) {
	out := t.TempDir()
	var seen string
	look := func(_ context.Context, _ run.Env, side run.Side, _ run.Plan) (run.Result, error) {
		data, _ := os.ReadFile(filepath.Join(out, "summary.md"))
		seen = string(data)
		return run.Result{Version: "1.0.0", Inputs: len(side.Files)}, nil
	}
	useTools(t, &fakeTool{name: census.ShellCheck, classes: []string{"shell"}, run: look})
	repo, _ := mergeRepo(t, map[string]string{"a.sh": "echo\n"})
	if _, _, _, err := reportIn(t, repo, reportFlags{out: out}, noEnv, nil); err != nil {
		t.Fatal(err)
	}
	if seen != placeholder {
		t.Fatalf("while the tool ran, summary.md held %q, want %q", seen, placeholder)
	}
}

func TestReportDeadlineFailsTheToolStillRunning(t *testing.T) {
	block := func(ctx context.Context, _ run.Env, _ run.Side, _ run.Plan) (run.Result, error) {
		<-ctx.Done()
		return run.Result{}, ctx.Err()
	}
	useTools(t, &fakeTool{name: census.ShellCheck, classes: []string{"shell"}, run: block}, &fakeTool{name: census.Ryl, classes: []string{"yaml"}})
	repo, _ := mergeRepo(t, map[string]string{"a.sh": "echo\n", "b.yaml": "a: 1\n"})
	// The deadline covers the report's own git reads too, so it leaves them room on a loaded box.
	failedRow, _, r, err := reportIn(t, repo, reportFlags{deadline: 5 * time.Second}, noEnv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !failedRow {
		t.Fatal("the report did not fail although a tool ran past its deadline")
	}
	// The tool still running names its side ("head: ..."); the tool the deadline kept from starting
	// has no side.
	for _, tool := range []string{census.ShellCheck, census.Ryl} {
		if row := rowOf(t, r, tool); row.Status != run.StatusFailed || !strings.HasSuffix(row.Reason, "the report's 5s deadline passed") {
			t.Errorf("%s row %+v, want FAILED: the report's 5s deadline passed", tool, row)
		}
	}
}

func TestReportRemovesTheBaseWorktree(t *testing.T) {
	useTools(t, &fakeTool{name: census.Golangci, classes: []string{"go"}, units: []string{"."}})
	repo, _ := mergeRepo(t, map[string]string{"a.go": "package a\n"})
	if _, _, r, err := reportIn(t, repo, reportFlags{}, noEnv, nil); err != nil {
		t.Fatal(err)
	} else if row := rowOf(t, r, census.Golangci); row.Status != run.StatusRan {
		t.Fatalf("row %+v, want ran", row)
	}
	if list := testgit.Git(t, repo, "worktree", "list", "--porcelain"); strings.Count(list, "worktree ") != 1 {
		t.Fatalf("worktree list %q, want the repository's own work tree alone", list)
	}
}

// TestReportKeepsTheWorktreesOnARunner: a GitHub runner is thrown away after the job, so the
// report spends none of its step's limit removing its worktrees there.
func TestReportKeepsTheWorktreesOnARunner(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	useTools(t, &fakeTool{name: census.Golangci, classes: []string{"go"}, units: []string{"."}})
	repo, _ := mergeRepo(t, map[string]string{"a.go": "package a\n"})
	onRunner := func(k string) string {
		if k == "GITHUB_ACTIONS" {
			return "true"
		}
		return ""
	}
	if _, _, _, err := reportIn(t, repo, reportFlags{}, onRunner, nil); err != nil {
		t.Fatal(err)
	}
	if list := testgit.Git(t, repo, "worktree", "list", "--porcelain"); strings.Count(list, "worktree ") != 2 {
		t.Fatalf("worktree list %q, want the base worktree kept beside the repository's own", list)
	}
}

// TestReportDeadlineCoversTheQueueRead: the deadline starts when the report does, so a queue read
// that never answers ends at it, with the wait named unknown and the selected tool FAILED.
func TestReportDeadlineCoversTheQueueRead(t *testing.T) {
	useTools(t, &fakeTool{name: census.ShellCheck, classes: []string{"shell"}})
	repo, _ := mergeRepo(t, map[string]string{"a.sh": "echo\n"})
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-done:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(done) })
	env := map[string]string{
		"GITHUB_API_URL": srv.URL, "GH_TOKEN": "t", "GITHUB_REPOSITORY": "acme/repo",
		"GITHUB_RUN_ID": "1", "GITHUB_RUN_ATTEMPT": "1", "RUNNER_NAME": "runner-9",
	}
	type answer struct {
		failed bool
		out    string
		r      report.Report
		err    error
	}
	got := make(chan answer, 1)
	go func() {
		failedRow, out, r, err := reportIn(t, repo, reportFlags{deadline: 5 * time.Second}, func(k string) string { return env[k] }, srv.Client())
		got <- answer{failedRow, out, r, err}
	}()
	select {
	case a := <-got:
		if a.err != nil {
			t.Fatal(a.err)
		}
		if !strings.Contains(a.out, "queue wait unknown") {
			t.Errorf("summary %q does not say the queue wait is unknown", a.out)
		}
		if row := rowOf(t, a.r, census.ShellCheck); row.Status != run.StatusFailed || !strings.HasSuffix(row.Reason, "the report's 5s deadline passed") {
			t.Errorf("row %+v, want FAILED: the report's 5s deadline passed", row)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the report did not end within 30s of its 5s deadline: the queue read is outside the deadline")
	}
}

// TestReportDeadlineIsTheJobsTimeLeft: with --job-timeout, the report ends where the job's limit
// leaves the steps after it their margin, and names that deadline.
func TestReportDeadlineIsTheJobsTimeLeft(t *testing.T) {
	useTools(t, &fakeTool{name: census.ShellCheck, classes: []string{"shell"}})
	repo, _ := mergeRepo(t, map[string]string{"a.sh": "echo\n"})
	started := time.Date(2026, 11, 29, 10, 1, 0, 0, time.UTC) // waitAPI: created 10:00, a 1m wait
	saved := nowFunc
	t.Cleanup(func() { nowFunc = saved })

	nowFunc = func() time.Time { return started.Add(20 * time.Minute) }
	getenv, client := waitAPI(t, time.Minute, http.StatusOK)
	_, out, r, err := reportIn(t, repo, reportFlags{deadline: 14 * time.Minute, jobTimeout: 30 * time.Minute}, getenv, client)
	if err != nil {
		t.Fatal(err)
	}
	if row := rowOf(t, r, census.ShellCheck); row.Status != run.StatusRan {
		t.Fatalf("row %+v, want ran with 7m left", row)
	}
	if !strings.Contains(out, "the report's deadline is 7m, what the job's 30m limit leaves less 3m") {
		t.Errorf("summary %q does not name the deadline the job's limit sets", out)
	}

	nowFunc = func() time.Time { return started.Add(28 * time.Minute) }
	getenv, client = waitAPI(t, time.Minute, http.StatusOK)
	_, _, r, err = reportIn(t, repo, reportFlags{deadline: 14 * time.Minute, jobTimeout: 30 * time.Minute}, getenv, client)
	if err != nil {
		t.Fatal(err)
	}
	if row := rowOf(t, r, census.ShellCheck); row.Status != run.StatusFailed || !strings.Contains(row.Reason, "the job's 30m limit") {
		t.Fatalf("row %+v, want FAILED naming the job's 30m limit", row)
	}
}

// TestReportNamesAGitattributesChangeAsAConfiguration: a census edit can move a changed file out
// of a tool's class and turn its base findings Fixed, so the summary names it beside the tools'
// configuration files.
func TestReportNamesAGitattributesChangeAsAConfiguration(t *testing.T) {
	useTools(t, &fakeTool{name: census.ShellCheck, classes: []string{"shell"}})
	repo, _ := mergeRepo(t, map[string]string{".gitattributes": testCensus + "notes/** quality-class=text\n", "a.sh": "echo\n"})
	_, _, r, err := reportIn(t, repo, reportFlags{}, noEnv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(r.ChangedConfigs, ".gitattributes") {
		t.Fatalf("ChangedConfigs = %v, want .gitattributes named", r.ChangedConfigs)
	}
}

// TestUnreadClassifiesEachSideInOneBatch: a change against the empty tree adds every tracked
// path, so classing them one git process each took minutes; each side is one batch.
func TestUnreadClassifiesEachSideInOneBatch(t *testing.T) {
	batches, single := 0, 0
	env := run.Env{
		Classes: func(side string, paths []string) (map[string]string, error) {
			batches++
			out := map[string]string{}
			for _, p := range paths {
				out[p] = "text"
			}
			return out, nil
		},
		ClassOf: func(side, path string) string {
			single++
			return "text"
		},
	}
	changes := []gitx.Change{{Status: 'A', Path: "a.txt"}, {Status: 'M', Path: "b.txt"}, {Status: 'D', Path: "c.txt"}, {Status: 'A', Path: "d.txt"}}
	got, err := unread(env, changes)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"text: Plain text that tests or people read. No linter applies."}) {
		t.Fatalf("unread = %q", got)
	}
	if batches > 2 || single != 0 {
		t.Fatalf("unread asked %d batches and %d single paths, want at most 2 batches and no single path", batches, single)
	}
}

// waitAPI answers the jobs route with one job on runner "runner-9" that waited wait.
func waitAPI(t *testing.T, wait time.Duration, status int) (func(string) string, *http.Client) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			http.Error(w, "refused", status)
			return
		}
		created := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
		if _, err := fmt.Fprintf(w, `{"jobs":[{"runner_name":"runner-9","created_at":%q,"started_at":%q}]}`,
			created.Format(time.RFC3339), created.Add(wait).Format(time.RFC3339)); err != nil {
			t.Errorf("write jobs response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	env := map[string]string{
		"GITHUB_API_URL": srv.URL, "GH_TOKEN": "t", "GITHUB_REPOSITORY": "acme/repo",
		"GITHUB_RUN_ID": "1", "GITHUB_RUN_ATTEMPT": "1", "RUNNER_NAME": "runner-9",
	}
	return func(k string) string { return env[k] }, srv.Client()
}

func TestBusyLimitSkipsTheWholeTreeToolsOnly(t *testing.T) {
	useTools(t, &fakeTool{name: census.Golangci, classes: []string{"go"}, units: []string{"."}}, &fakeTool{name: census.Ryl, classes: []string{"yaml"}})
	repo, _ := mergeRepo(t, map[string]string{"a.go": "package a\n", "b.yaml": "a: 1\n"})
	getenv, client := waitAPI(t, 7*time.Minute+12*time.Second, http.StatusOK)
	failedRow, _, r, err := reportIn(t, repo, reportFlags{}, getenv, client)
	if err != nil || failedRow {
		t.Fatalf("failed %v, err %v: a skipped row fails nothing", failedRow, err)
	}
	if row := rowOf(t, r, census.Golangci); row.Status != run.StatusSkipped || row.Reason != "lint waited 7m12s for a runner, above the 5m limit" {
		t.Fatalf("golangci-lint row %+v, want skipped naming the wait", row)
	}
	if row := rowOf(t, r, census.Ryl); row.Status != run.StatusRan {
		t.Fatalf("ryl row %+v, want ran: the busy limit sheds only the whole-tree tools", row)
	}
	if list := testgit.Git(t, repo, "worktree", "list", "--porcelain"); strings.Count(list, "worktree ") != 1 {
		t.Fatalf("worktree list %q: no base worktree is made when every whole-tree tool is skipped", list)
	}
}

func TestBusyReadFailureSkipsNothing(t *testing.T) {
	useTools(t, &fakeTool{name: census.Golangci, classes: []string{"go"}, units: []string{"."}})
	repo, _ := mergeRepo(t, map[string]string{"a.go": "package a\n"})
	getenv, client := waitAPI(t, 0, http.StatusInternalServerError)
	_, stdout, r, err := reportIn(t, repo, reportFlags{}, getenv, client)
	if err != nil {
		t.Fatal(err)
	}
	if row := rowOf(t, r, census.Golangci); row.Status != run.StatusRan {
		t.Fatalf("row %+v, want ran", row)
	}
	if !strings.Contains(stdout, "queue wait unknown") {
		t.Fatalf("summary %q does not say the queue wait is unknown", stdout)
	}
}

func TestAllToolsSelectByTheirClasses(t *testing.T) {
	all := tools.All()
	var names []string
	for _, tool := range all {
		names = append(names, tool.Name())
	}
	if !slices.Equal(names, census.ToolNames) {
		t.Fatalf("tools.All() = %v, want %v in the summary's order", names, census.ToolNames)
	}
	for _, class := range census.Table() {
		env := run.Env{ClassOf: func(string, string) string { return class.Name }}
		// A path whose base name matches no tool's trigger.
		changes := []gitx.Change{{Status: 'M', Path: "dir/changed.data"}}
		var got []string
		for _, tool := range all {
			b, h, whole, err := run.Select(tool, env, changes)
			if err != nil {
				t.Fatal(err)
			}
			if len(b) > 0 || len(h) > 0 || whole {
				got = append(got, tool.Name())
			}
		}
		if !slices.Equal(got, class.Tools) {
			t.Errorf("a change of a %s file runs %v, and the census table names %v", class.Name, got, class.Tools)
		}
	}
}
