package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/report"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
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

// fakeTool is a tool of the report whose Run a test decides. Its name is one of
// census.ToolNames, whose classes select it. With no run set, it finds one finding on each file
// of the side.
type fakeTool struct {
	name  string
	units []string
	run   func(ctx context.Context, env run.Env, side run.Side, plan run.Plan) (run.Result, error)
}

func (f *fakeTool) Name() string       { return f.name }
func (f *fakeTool) Triggers() []string { return nil }
func (f *fakeTool) Configs() []string  { return nil }
func (f *fakeTool) Plan(_ context.Context, _ run.Env, _, _ []string, whole bool) (run.Plan, error) {
	return run.Plan{Pin: "1.0.0", Units: f.units, Whole: whole}, nil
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
	useTools(t, &fakeTool{name: census.ShellCheck, run: refuse})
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
	useTools(t, &fakeTool{name: census.ShellCheck})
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
	useTools(t, &fakeTool{name: census.ShellCheck})
	repo := testgit.Init(t, map[string]string{".gitattributes": testCensus, "a.sh": "echo\n"})
	out := t.TempDir()
	_, _, _, err := reportIn(t, repo, reportFlags{out: out}, noEnv, nil)
	if err == nil || !strings.Contains(err.Error(), "--base") {
		t.Fatalf("err = %v, want a refusal that names --base", err)
	}
	for _, name := range []string{"summary.md", "check-summary.md"} {
		got, err := os.ReadFile(filepath.Join(out, name))
		if err != nil || string(got) != placeholder {
			t.Fatalf("after the early failure, %s held %q (%v), want %q", name, got, err, placeholder)
		}
	}
}

// TestReportRefusesABaseTheCloneLacksAndFetchesNothing holds the report to the history its clone
// holds. The pr-title job's history step leaves the base in its checkout, and a fetch by the
// report would make a developer's whole clone shallow (with a depth) or hide a job whose history
// step did not run (without one). The origin holds every commit each case names: a one-commit
// clone of the merge lacks its first parent, the default base; a whole clone of main lacks a
// commit of another branch named with --base; and a partial clone of main without file contents,
// as the history step leaves a CI checkout, lacks that commit too, where git would fetch it from
// origin the moment a read names it. Each is refused, naming the base, and leaves its clone
// without that commit and as shallow or whole as it was.
func TestReportRefusesABaseTheCloneLacksAndFetchesNothing(t *testing.T) {
	useTools(t, &fakeTool{name: census.ShellCheck})
	origin, mainTip := mergeRepo(t, map[string]string{"a.sh": "echo\n"})
	testgit.Git(t, origin, "checkout", "-q", "-b", "side", mainTip)
	side := testgit.Commit(t, origin, map[string]string{"b.sh": "echo\n"}, nil, "side")
	testgit.Git(t, origin, "checkout", "-q", "main")
	// The origin serves any commit reachable from a ref by its sha, and a filtered fetch, as
	// GitHub does, so a fetch by the report would bring the base rather than fail.
	testgit.Git(t, origin, "config", "uploadpack.allowReachableSHA1InWant", "true")
	testgit.Git(t, origin, "config", "uploadpack.allowFilter", "true")
	// stored is true when the clone's own object store holds the object; it reads no remote.
	stored := func(clone, object string) bool {
		all := testgit.Git(t, clone, "cat-file", "--batch-all-objects", "--batch-check=%(objectname)")
		return slices.Contains(strings.Split(all, "\n"), object)
	}
	for _, c := range []struct {
		name, filter, depth, base, missing, shallow string
	}{
		{name: "a one-commit clone, the merge's first parent", depth: "--depth=1", missing: mainTip, shallow: "true"},
		{name: "a whole clone, a commit of another branch", base: side, missing: side, shallow: "false"},
		{name: "a partial clone, a commit of another branch", filter: "--filter=blob:none", base: side, missing: side, shallow: "false"},
	} {
		t.Run(c.name, func(t *testing.T) {
			clone := t.TempDir()
			args := []string{"clone", "-q", "--no-tags", "--single-branch", "--branch", "main"}
			for _, arg := range []string{c.depth, c.filter} {
				if arg != "" {
					args = append(args, arg)
				}
			}
			testgit.Git(t, clone, append(args, "file://"+origin, ".")...)
			if stored(clone, c.missing) {
				t.Fatalf("the fixture: the clone holds %s already, so no case could refuse it", c.missing)
			}
			if c.filter != "" && testgit.Git(t, clone, "config", "remote.origin.promisor") != "true" {
				t.Fatalf("the fixture: the clone is not a partial clone of origin, so no lazy fetch could reach the base")
			}
			_, _, _, err := reportIn(t, clone, reportFlags{base: c.base}, noEnv, nil)
			if err == nil || !strings.Contains(err.Error(), "the base "+c.missing+" is not in this clone, and the report fetches nothing") {
				t.Fatalf("err = %v, want a refusal that names the base %s", err, c.missing)
			}
			if stored(clone, c.missing) {
				t.Fatalf("the clone holds %s after the report: it fetched the base", c.missing)
			}
			if got := testgit.Git(t, clone, "rev-parse", "--is-shallow-repository"); got != c.shallow {
				t.Fatalf("the clone's shallow state is %s after the report, want %s", got, c.shallow)
			}
		})
	}
}

func TestReportExitsOneOnAFailedRow(t *testing.T) {
	unreadable := func(context.Context, run.Env, run.Side, run.Plan) (run.Result, error) {
		return run.Result{}, &run.Unreadable{Reason: "planted: cannot read"}
	}
	useTools(t, &fakeTool{name: census.ShellCheck, run: unreadable})
	repo, _ := mergeRepo(t, map[string]string{"a.sh": "echo\n"})
	code, stdout, stderr := runQuality(t, "report", "--repo", repo, "--out", t.TempDir())
	if code != 1 {
		t.Fatalf("exit %d, want 1; stdout %q stderr %q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "planted: cannot read") {
		t.Fatalf("summary %q does not name the reason", stdout)
	}
}

// TestReportWritesTheChecksConclusion: the post step reads conclusion beside check-summary.md. A
// PARTIAL row is neutral and exits 0; a FAILED row, a tool that could not read its input, is
// failure and exits 1, and so is a path with no class.
func TestReportWritesTheChecksConclusion(t *testing.T) {
	partial := func(_ context.Context, _ run.Env, side run.Side, _ run.Plan) (run.Result, error) {
		return run.Result{Version: "1.0.0", Inputs: len(side.Files), Unread: []string{"b.sh"}}, nil
	}
	unreadable := func(context.Context, run.Env, run.Side, run.Plan) (run.Result, error) {
		return run.Result{}, &run.Unreadable{Reason: "planted: cannot read"}
	}
	for _, c := range []struct {
		name   string
		run    func(context.Context, run.Env, run.Side, run.Plan) (run.Result, error)
		change map[string]string
		code   int
		want   string
	}{
		{"clean", nil, map[string]string{"a.sh": "echo\n"}, 0, "success"},
		{"partial", partial, map[string]string{"a.sh": "echo\n"}, 0, "neutral"},
		{"failed row", unreadable, map[string]string{"a.sh": "echo\n"}, 1, "failure"},
		{"unclassified path", nil, map[string]string{"a.sh": "echo\n", "planted.qrk": "q\n"}, 1, "failure"},
	} {
		t.Run(c.name, func(t *testing.T) {
			useTools(t, &fakeTool{name: census.ShellCheck, run: c.run})
			repo, _ := mergeRepo(t, c.change)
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
	useTools(t, &fakeTool{name: census.ShellCheck}, &fakeTool{name: census.Ryl})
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

// TestReportWritesBoundedCheckSummaryAndFullStepSummary: summary.md, the job summary, keeps every
// finding, and check-summary.md, the check run's, fits GitHub's limit: the same text for a report
// that fits it, and for one that does not the findings that fit and how many it left out.
// TestSummaryTruncatesAtTheLimitAndSaysHowMany holds the whole lines and the closed <details>.
func TestReportWritesBoundedCheckSummaryAndFullStepSummary(t *testing.T) {
	// GitHub refuses a check run's summary longer than this many characters; a summary of no more
	// bytes is within it.
	const githubCheckSummaryChars = 65_535
	const message = "グロブと単語分割を防ぐため、変数を二重引用符で囲んでください。"
	for _, c := range []struct {
		name     string
		findings int
		cut      bool
	}{
		{"fits", 3, false},
		{"truncates", 2000, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			findings := make([]diag.Finding, c.findings)
			for i := range findings {
				findings[i] = diag.Finding{Tool: census.ShellCheck, Rule: "SC2086", Path: "a.sh", Line: i + 1, Message: message, Anchor: fmt.Sprintf("finding %d", i)}
			}
			useTools(t, &fakeTool{name: census.ShellCheck, run: func(_ context.Context, _ run.Env, side run.Side, _ run.Plan) (run.Result, error) {
				result := run.Result{Version: "1.0.0", Inputs: len(side.Files)}
				if side.Name == "head" {
					result.Findings = findings
				}
				return result, nil
			}})
			repo, _ := mergeRepo(t, map[string]string{"a.sh": "echo\n"})
			out := t.TempDir()
			summaryFile := filepath.Join(t.TempDir(), "step-summary.md")
			failedRow, stdout, r, err := reportIn(t, repo, reportFlags{out: out, summary: summaryFile}, noEnv, nil)
			if err != nil || failedRow {
				t.Fatalf("failed %v, err %v", failedRow, err)
			}
			read := func(path string) string {
				t.Helper()
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			step, check := read(filepath.Join(out, "summary.md")), read(filepath.Join(out, "check-summary.md"))
			if appended := read(summaryFile); appended != step || stdout != "" {
				t.Fatalf("the step summary appended %d bytes and stdout %q; want summary.md's %d bytes and nothing", len(appended), stdout, len(step))
			}
			// Each finding's line, its message whole: neither summary is the placeholder.
			shown := func(s string) int { return strings.Count(s, " SC2086 "+message+"\n") }
			if shown(step) != c.findings {
				t.Fatalf("summary.md shows %d findings, want all %d", shown(step), c.findings)
			}
			if len(check) > githubCheckSummaryChars || !utf8.ValidString(check) {
				t.Fatalf("check-summary.md is %d bytes, valid UTF-8 %v; want valid text within GitHub's %d characters", len(check), utf8.ValidString(check), githubCheckSummaryChars)
			}
			if !c.cut {
				if check != step {
					t.Fatalf("check-summary.md %q differs from summary.md %q, which fits GitHub's limit", check, step)
				}
			} else {
				if len(step) <= githubCheckSummaryChars {
					t.Fatalf("summary.md is %d bytes, too few to exceed GitHub's %d characters", len(step), githubCheckSummaryChars)
				}
				lines := strings.Split(strings.TrimSuffix(check, "\n"), "\n")
				var more int
				if _, err := fmt.Sscanf(lines[len(lines)-1], "%d more findings are in the artifact quality-report.", &more); err != nil || shown(check) == 0 || shown(check)+more != c.findings {
					t.Fatalf("check-summary.md shows %d findings and ends %q (%v); want some shown and the rest of %d counted", shown(check), lines[len(lines)-1], err, c.findings)
				}
			}
			row := rowOf(t, r, census.ShellCheck)
			if len(row.Delta.New) != c.findings || row.Delta.New[c.findings-1].Message != message {
				t.Fatalf("report.json kept %d findings; want all %d with the whole message", len(row.Delta.New), c.findings)
			}
		})
	}
}

func TestReportWritesThePlaceholderSummaryFirst(t *testing.T) {
	out := t.TempDir()
	seen := map[string]string{}
	look := func(_ context.Context, _ run.Env, side run.Side, _ run.Plan) (run.Result, error) {
		for _, name := range []string{"summary.md", "check-summary.md"} {
			data, err := os.ReadFile(filepath.Join(out, name))
			if err != nil {
				return run.Result{}, fmt.Errorf("read %s: %w", name, err)
			}
			seen[name] = string(data)
		}
		return run.Result{Version: "1.0.0", Inputs: len(side.Files)}, nil
	}
	useTools(t, &fakeTool{name: census.ShellCheck, run: look})
	repo, _ := mergeRepo(t, map[string]string{"a.sh": "echo\n"})
	if _, _, _, err := reportIn(t, repo, reportFlags{out: out}, noEnv, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"summary.md", "check-summary.md"} {
		if seen[name] != placeholder {
			t.Fatalf("while the tool ran, %s held %q, want %q", name, seen[name], placeholder)
		}
	}
}

func TestReportDeadlineFailsTheToolStillRunning(t *testing.T) {
	block := func(ctx context.Context, _ run.Env, _ run.Side, _ run.Plan) (run.Result, error) {
		<-ctx.Done()
		return run.Result{}, ctx.Err()
	}
	useTools(t, &fakeTool{name: census.ShellCheck, run: block}, &fakeTool{name: census.Ryl})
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

func TestReportRunsFileToolsBeforeWholeTreeTools(t *testing.T) {
	for _, stopWholeTree := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop whole-tree tool=%v", stopWholeTree), func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			stopped := errors.New("planted report deadline")
			wholeTreeStarted := make(chan struct{})
			if stopWholeTree {
				go func() {
					select {
					case <-wholeTreeStarted:
						cancel(stopped)
					case <-ctx.Done():
					}
				}()
			}
			var executed []string
			var all []run.Tool
			for _, name := range census.ToolNames {
				tool := &fakeTool{name: name}
				if name == census.Golangci || name == census.Tsc || name == census.Depcruise || name == census.Knip {
					tool.units = []string{"."}
				}
				tool.run = func(callCtx context.Context, _ run.Env, side run.Side, _ run.Plan) (run.Result, error) {
					executed = append(executed, name+" "+side.Name)
					if stopWholeTree && name == census.Golangci {
						close(wholeTreeStarted)
						<-callCtx.Done()
						return run.Result{}, callCtx.Err()
					}
					return run.Result{Version: "1.0.0", Inputs: len(side.Files)}, nil
				}
				all = append(all, tool)
			}
			useTools(t, all...)
			attributes := testCensus + "*.ts quality-class=typescript\n*.sql quality-class=sql\n"
			repo := testgit.Init(t, map[string]string{
				".gitattributes": attributes,
				"a.go":           "package a\n",
				"a.ts":           "export const a = 1;\n",
				"a.sh":           "echo base\n",
				"a.sql":          "select 1;\n",
				"a.yaml":         "a: 1\n",
				"a.md":           "# base\n",
			})
			base := testgit.Git(t, repo, "rev-parse", "HEAD")
			testgit.Commit(t, repo, map[string]string{
				"a.go":   "package a\nvar A = 1\n",
				"a.ts":   "export const a = 2;\n",
				"a.sh":   "echo head\n",
				"a.sql":  "select 2;\n",
				"a.yaml": "a: 2\n",
				"a.md":   "# head\n",
			}, nil, "change")
			out := t.TempDir()
			var summary bytes.Buffer
			failedRow, err := runReport(ctx, reportFlags{
				repo: repo, base: base, head: "HEAD", out: out, deadline: time.Minute,
			}, &summary, noEnv, nil)
			if err != nil || failedRow != stopWholeTree {
				t.Fatalf("failed %v, err %v; want failed %v", failedRow, err, stopWholeTree)
			}
			data, err := os.ReadFile(filepath.Join(out, "report.json"))
			if err != nil {
				t.Fatal(err)
			}
			var r report.Report
			if err := json.Unmarshal(data, &r); err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, row := range r.Rows {
				names = append(names, row.Tool)
			}
			if !slices.Equal(names, census.ToolNames) {
				t.Fatalf("row order %v, want %v", names, census.ToolNames)
			}
			want := []string{
				"shellcheck base", "shellcheck head", "sqruff base", "sqruff head",
				"ryl base", "ryl head", "markdownlint base", "markdownlint head",
				"golangci-lint base",
			}
			if !stopWholeTree {
				want = append(want, "golangci-lint head", "tsc base", "tsc head",
					"dependency-cruiser base", "dependency-cruiser head", "knip base", "knip head")
			}
			if !slices.Equal(executed, want) {
				t.Errorf("executed %v, want %v", executed, want)
			}
			for _, name := range []string{census.ShellCheck, census.Sqruff, census.Ryl, census.Markdownlint} {
				if row := rowOf(t, r, name); row.Status != run.StatusRan || row.Inputs != [2]int{1, 1} {
					t.Errorf("%s row %+v, want both sides read before the whole-tree tool", name, row)
				}
			}
			for _, name := range []string{census.Golangci, census.Tsc, census.Depcruise, census.Knip} {
				row := rowOf(t, r, name)
				if stopWholeTree {
					if row.Status != run.StatusFailed || !strings.Contains(row.Reason, stopped.Error()) {
						t.Errorf("%s row %+v, want FAILED naming the report deadline", name, row)
					}
				} else if row.Status != run.StatusRan || row.Inputs != [2]int{1, 1} {
					t.Errorf("%s row %+v, want both sides read", name, row)
				}
			}
		})
	}
}

func TestReportRemovesTheBaseWorktree(t *testing.T) {
	useTools(t, &fakeTool{name: census.Golangci, units: []string{"."}})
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

// A real deferred Git removal takes longer than the cancellation grace, with dependencies in
// the worktree. Delay only removal so the regression does not depend on filesystem speed.
func TestReportNormalTeardownRemovesPreparedWorktreeAfterCleanupGrace(t *testing.T) {
	if runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
		t.Skip("the delayed Git wrapper requires a POSIX shell")
	}
	repo, _ := mergeRepo(t, map[string]string{"a.go": "package a\n"})
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	delay := reportCleanupTimeout + time.Second
	script := fmt.Sprintf(`#!/bin/sh
if [ "$3" = worktree ] && [ "$4" = remove ]; then
	sleep %d || exit
fi
exec "$QUALITY_TEST_REAL_GIT" "$@"
`, int(delay/time.Second))
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUALITY_TEST_REAL_GIT", realGit)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var baseRoot string
	prepare := func(_ context.Context, _ run.Env, side run.Side, _ run.Plan) (run.Result, error) {
		if side.Name == "base" {
			baseRoot = side.Root
			testgit.Write(t, baseRoot, map[string]string{"node_modules/fixture/index.js": "module.exports = {};\n"})
		}
		return run.Result{Version: "1.0.0", Inputs: 1}, nil
	}
	useTools(t, &fakeTool{name: census.Golangci, units: []string{"."}, run: prepare})
	stubWorker(t, jobStarted, nil)
	atJobMinute(t, 20)
	started := time.Now()
	failedRow, _, r, err := reportIn(t, repo, reportFlags{deadline: 14 * time.Minute, jobTimeout: 30 * time.Minute}, noEnv, nil)
	if err != nil || failedRow {
		t.Fatalf("report = failed %v, %v; want successful normal teardown", failedRow, err)
	}
	if row := rowOf(t, r, census.Golangci); row.Status != run.StatusRan {
		t.Fatalf("row %+v, want ran", row)
	}
	if elapsed := time.Since(started); elapsed < delay {
		t.Fatalf("report and teardown took %v, want a removal delayed by %v", elapsed, delay)
	}
	if baseRoot == "" {
		t.Fatal("the report did not prepare a base worktree")
	}
	if _, err := os.Stat(baseRoot); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("prepared worktree remains: %v", err)
	}
	if list := testgit.Git(t, repo, "worktree", "list", "--porcelain"); strings.Count(list, "worktree ") != 1 {
		t.Fatalf("worktree list %q, want the repository's own worktree alone after slow removal", list)
	}
}

// The job deadline expires inside a real deferred removal, after successful rows and outputs.
// It must start the removal grace without waiting for the report's longer deadline.
func TestReportNormalTeardownObservesEarlierJobDeadline(t *testing.T) {
	if runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
		t.Skip("the blocked Git wrapper requires a POSIX shell")
	}
	repo, _ := mergeRepo(t, map[string]string{"a.go": "package a\n"})
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	removing := filepath.Join(bin, "removing")
	script := `#!/bin/sh
if [ "$3" = worktree ] && [ "$4" = remove ]; then
	: > "$QUALITY_TEST_REMOVAL_STARTED"
	exec sleep 60
fi
exec "$QUALITY_TEST_REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUALITY_TEST_REAL_GIT", realGit)
	t.Setenv("QUALITY_TEST_REMOVAL_STARTED", removing)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var jobEnds time.Time
	observe := func(ctx context.Context, _ run.Env, _ run.Side, _ run.Plan) (run.Result, error) {
		jobEnds, _ = ctx.Deadline()
		return run.Result{Version: "1.0.0", Inputs: 1}, nil
	}
	useTools(t, &fakeTool{name: census.Golangci, units: []string{"."}, run: observe})
	stubWorker(t, jobStarted, nil)
	atJobMinute(t, 27)
	clock := nowFunc
	nowFunc = func() time.Time { return clock().Add(-5 * time.Second) }
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	// A wrong caller context must fail here rather than wait for the 14-minute report limit.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var stdout bytes.Buffer
	f := reportFlags{repo: repo, head: "HEAD", out: t.TempDir(), deadline: 14 * time.Minute, jobTimeout: 30 * time.Minute}
	failedRow, err := runReport(ctx, f, &stdout, noEnv, nil)
	finished := time.Now()
	if err != nil || failedRow {
		t.Fatalf("report = failed %v, %v; want successful rows before deferred removal", failedRow, err)
	}
	if !strings.Contains(stdout.String(), "the report's deadline is 5s, what the job's 30m limit leaves less 3m") {
		t.Fatalf("summary %q does not name the earlier job deadline", stdout.String())
	}
	info, err := os.Stat(removing)
	if err != nil {
		t.Fatalf("deferred worktree removal did not start: %v", err)
	}
	if jobEnds.IsZero() || !info.ModTime().Before(jobEnds) {
		t.Fatalf("removal started at %v, want before the job deadline %v", info.ModTime(), jobEnds)
	}
	if ctx.Err() != nil {
		t.Fatalf("teardown waited for the test's root guard instead of the earlier job deadline: %v", ctx.Err())
	}
	if afterDeadline := finished.Sub(jobEnds); afterDeadline < reportCleanupTimeout || afterDeadline > reportCleanupTimeout+5*time.Second {
		t.Fatalf("teardown ended %v after the job deadline, want one %v grace plus session and pipe bounds", afterDeadline, reportCleanupTimeout)
	}
	for _, want := range []string{
		"quality: remove base worktree ",
		"git worktree remove --force ",
		"context canceled",
		fmt.Sprintf("the %v cleanup grace after cancellation passed: context deadline exceeded", reportCleanupTimeout),
	} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("cleanup log %q lacks %q", logs.String(), want)
		}
	}
}

func TestReportRemovesTheBaseWorktreeAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopReport := func(ctx context.Context, _ run.Env, _ run.Side, _ run.Plan) (run.Result, error) {
		cancel()
		return run.Result{}, ctx.Err()
	}
	useTools(t, &fakeTool{name: census.Golangci, units: []string{"."}, run: stopReport})
	repo, _ := mergeRepo(t, map[string]string{"a.go": "package a\n"})
	var stdout bytes.Buffer
	f := reportFlags{repo: repo, head: "HEAD", out: t.TempDir(), deadline: time.Minute}
	if failedRow, err := runReport(ctx, f, &stdout, noEnv, nil); err != nil || !failedRow {
		t.Fatalf("cancelled report = failed %v, %v; want a failed row and no output error", failedRow, err)
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("report context ended with %v, want context.Canceled", ctx.Err())
	}
	if list := testgit.Git(t, repo, "worktree", "list", "--porcelain"); strings.Count(list, "worktree ") != 1 {
		t.Fatalf("worktree list after cancellation %q, want the repository's own worktree alone", list)
	}
}

// TestReportKeepsTheWorktreesOnARunner: a GitHub runner is thrown away after the job, so the
// report spends none of its step's limit removing its worktrees there.
func TestReportKeepsTheWorktreesOnARunner(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	useTools(t, &fakeTool{name: census.Golangci, units: []string{"."}})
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

func TestReportCleanupsBoundBlockedRemovalAfterCancellation(t *testing.T) {
	for _, phase := range []string{"already cancelled", "during removal", "report deadline"} {
		t.Run(phase, func(t *testing.T) {
			var logs bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(previous) })

			type cleanupKey struct{}
			parent := context.WithValue(context.Background(), cleanupKey{}, "kept")
			var reportCtx context.Context
			var cancel context.CancelFunc
			if phase == "report deadline" {
				reportCtx, cancel = context.WithTimeout(parent, 100*time.Millisecond)
			} else {
				reportCtx, cancel = context.WithCancel(parent)
			}
			defer cancel()
			if phase == "already cancelled" {
				cancel()
			}
			cleanup := &cleanups{}
			var order []string
			var removalCtx context.Context
			cleanupErr := errors.New("next removal failed")
			cleanup.add("earlier removal", func(ctx context.Context) error {
				order = append(order, "earlier")
				if ctx != removalCtx || !errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
					t.Errorf("later cleanup did not share the exhausted context: %v", context.Cause(ctx))
				}
				return cleanupErr
			})
			cleanup.add("blocked removal", func(ctx context.Context) error {
				order = append(order, "blocked")
				removalCtx = ctx
				if ctx.Err() != nil || ctx.Value(cleanupKey{}) != "kept" {
					t.Errorf("cleanup inherited cancellation or lost context values: %v", ctx.Err())
				}
				if deadline, ok := ctx.Deadline(); ok {
					t.Errorf("cleanup has a fixed deadline %v before its cancellation grace ends", deadline)
				}
				if phase == "during removal" {
					timer := time.AfterFunc(100*time.Millisecond, cancel)
					defer timer.Stop()
				}
				<-reportCtx.Done()
				cancelled := time.Now()
				guard := time.NewTimer(reportCleanupTimeout + time.Second)
				defer guard.Stop()
				select {
				case <-ctx.Done():
					if cause := context.Cause(ctx); !errors.Is(cause, context.DeadlineExceeded) {
						t.Errorf("cleanup cause = %v, want exhausted cancellation grace", cause)
					}
					if elapsed := time.Since(cancelled); elapsed > reportCleanupTimeout+time.Second {
						t.Errorf("cleanup took %v after cancellation, want one %v grace", elapsed, reportCleanupTimeout)
					}
					return ctx.Err()
				case <-guard.C:
					t.Error("blocked cleanup did not end within its shared cancellation grace")
					return errors.New("cleanup test guard expired")
				}
			})
			started := time.Now()
			cleanup.run(reportCtx)
			if elapsed := time.Since(started); elapsed < reportCleanupTimeout {
				t.Errorf("cleanup took %v, want the full %v cancellation grace", elapsed, reportCleanupTimeout)
			}
			if phase == "report deadline" && !errors.Is(reportCtx.Err(), context.DeadlineExceeded) {
				t.Errorf("report context ended with %v, want its deadline", reportCtx.Err())
			}
			if !slices.Equal(order, []string{"blocked", "earlier"}) {
				t.Fatalf("cleanup order = %v, want last-made first and continuation after failure", order)
			}
			grace := fmt.Sprintf("the %v cleanup grace after cancellation passed: context deadline exceeded", reportCleanupTimeout)
			for _, want := range []string{
				"quality: remove blocked removal: context canceled (" + grace + ")",
				"quality: remove earlier removal: next removal failed (" + grace + ")",
			} {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("cleanup log %q lacks %q", logs.String(), want)
				}
			}
		})
	}
}

func TestReportCleanupsStopGraceWhenNormalRemovalFinishes(t *testing.T) {
	for _, cancelDuringRemoval := range []bool{false, true} {
		for range 100 {
			reportCtx, cancel := context.WithCancel(context.Background())
			var removalCtx context.Context
			cleanup := &cleanups{}
			cleanup.add("normal removal", func(ctx context.Context) error {
				removalCtx = ctx
				if _, ok := ctx.Deadline(); ok || ctx.Err() != nil {
					t.Errorf("normal removal started with a deadline or cancellation: %v", ctx.Err())
				}
				if cancelDuringRemoval {
					cancel()
				}
				return nil
			})
			cleanup.run(reportCtx)
			cancel()
			select {
			case <-removalCtx.Done():
				if cause := context.Cause(removalCtx); !errors.Is(cause, context.Canceled) {
					t.Fatalf("finished removal cause = %v, want released context without grace expiry", cause)
				}
			default:
				t.Fatal("finished removal kept its cleanup context live")
			}
		}
	}
}

func TestReportCleanupsSkipRunnerRemovals(t *testing.T) {
	cleanup := &cleanups{skip: true}
	cleanup.add("runner worktree", func(context.Context) error {
		t.Error("runner cleanup ran")
		return errors.New("runner cleanup must be skipped")
	})
	cleanup.run(context.Background())
}

// TestReportDeadlineCoversTheQueueRead: the deadline starts when the report does, so a queue read
// that never answers ends at it, with the wait named unknown and the selected tool FAILED.
func TestReportDeadlineCoversTheQueueRead(t *testing.T) {
	useTools(t, &fakeTool{name: census.ShellCheck})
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

// jobStarted is when the jobs of waitAPI and stubWorker started: created 10:00, a 1m wait.
var jobStarted = time.Date(2026, 11, 29, 10, 1, 0, 0, time.UTC)

// atJobMinute sets the report's clock to minutes after jobStarted.
func atJobMinute(t *testing.T, minutes int) {
	t.Helper()
	saved := nowFunc
	t.Cleanup(func() { nowFunc = saved })
	nowFunc = func() time.Time { return jobStarted.Add(time.Duration(minutes) * time.Minute) }
}

// TestReportDeadlineIsTheJobsTimeLeft: with --job-timeout, the report ends where the job's limit
// leaves the steps after it their margin, and names that deadline.
func TestReportDeadlineIsTheJobsTimeLeft(t *testing.T) {
	useTools(t, &fakeTool{name: census.ShellCheck})
	repo, _ := mergeRepo(t, map[string]string{"a.sh": "echo\n"})

	atJobMinute(t, 20)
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

	atJobMinute(t, 28)
	getenv, client = waitAPI(t, time.Minute, http.StatusOK)
	_, _, r, err = reportIn(t, repo, reportFlags{deadline: 14 * time.Minute, jobTimeout: 30 * time.Minute}, getenv, client)
	if err != nil {
		t.Fatal(err)
	}
	if row := rowOf(t, r, census.ShellCheck); row.Status != run.StatusFailed || !strings.Contains(row.Reason, "the job's 30m limit") {
		t.Fatalf("row %+v, want FAILED naming the job's 30m limit", row)
	}
}

// stubWorker makes the report read the job's Runner.Worker start as started, or as err.
func stubWorker(t *testing.T, started time.Time, err error) {
	t.Helper()
	saved := workerStart
	workerStart = func() (time.Time, error) { return started, err }
	t.Cleanup(func() { workerStart = saved })
}

// TestReportDeadlineFallsBackToTheWorkersStart: with the job's record unread, the job's start is
// its Runner.Worker's, so a late job still ends inside its limit.
func TestReportDeadlineFallsBackToTheWorkersStart(t *testing.T) {
	useTools(t, &fakeTool{name: census.ShellCheck})
	repo, _ := mergeRepo(t, map[string]string{"a.sh": "echo\n"})
	stubWorker(t, jobStarted, nil)
	atJobMinute(t, 28)
	getenv, client := waitAPI(t, 0, http.StatusInternalServerError)
	_, out, r, err := reportIn(t, repo, reportFlags{deadline: 14 * time.Minute, jobTimeout: 30 * time.Minute}, getenv, client)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "queue wait unknown") {
		t.Errorf("summary %q does not say the queue wait is unknown", out)
	}
	if row := rowOf(t, r, census.ShellCheck); row.Status != run.StatusFailed || !strings.Contains(row.Reason, "the job's 30m limit") {
		t.Fatalf("row %+v, want FAILED naming the job's 30m limit: the Runner.Worker started 28m ago", row)
	}
}

// TestReportJobDeadlineCancelsMemoizedGitReads: Env is made before jobLimits narrows the
// report's context, but an uncached class or configuration read must stop at the job's deadline.
func TestReportJobDeadlineCancelsMemoizedGitReads(t *testing.T) {
	for _, c := range []struct {
		name string
		read func(run.Env) error
	}{
		{"classes", func(env run.Env) error {
			_, err := env.Classes("head", []string{"README.md"})
			return err
		}},
		{"configuration", func(env run.Env) error {
			_, _, err := env.ConfigSource("README.md")
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			readErr := make(chan error, 1)
			block := func(ctx context.Context, env run.Env, _ run.Side, _ run.Plan) (run.Result, error) {
				<-ctx.Done()
				readErr <- c.read(env)
				if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
					t.Errorf("the narrowed context ended with %v, want deadline exceeded", ctx.Err())
				}
				return run.Result{}, ctx.Err()
			}
			useTools(t, &fakeTool{name: census.ShellCheck, run: block}, &fakeTool{name: census.Ryl})
			repo, _ := mergeRepo(t, map[string]string{"a.sh": "echo\n", "b.yaml": "a: 1\n"})
			stubWorker(t, jobStarted, nil)
			atJobMinute(t, 27)
			clock := nowFunc
			nowFunc = func() time.Time { return clock().Add(-time.Second) }
			failedRow, _, r, err := reportIn(t, repo, reportFlags{deadline: 14 * time.Minute, jobTimeout: 30 * time.Minute}, noEnv, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !failedRow {
				t.Fatal("the report did not fail at the job's deadline")
			}
			select {
			case err := <-readErr:
				if err == nil {
					t.Fatal("an uncached Git read succeeded after the job's deadline")
				}
			default:
				t.Fatal("the memoized Git read did not return before the report ended")
			}
			for _, tool := range []string{census.ShellCheck, census.Ryl} {
				row := rowOf(t, r, tool)
				if row.Status != run.StatusFailed || !strings.HasSuffix(row.Reason, "the report's 1s deadline passed, what the job's 30m limit leaves less 3m") {
					t.Errorf("%s row %+v, want FAILED naming the narrowed job deadline", tool, row)
				}
			}
		})
	}
}

// TestReportWithNoJobStartFailsTheWholeTreeTools: with neither the job's record nor its
// Runner.Worker to read, nothing keeps a late job inside its limit, so the busy shed's tools do
// not run, their rows are FAILED and fail the report, and the others run.
func TestReportWithNoJobStartFailsTheWholeTreeTools(t *testing.T) {
	useTools(t, &fakeTool{name: census.Golangci, units: []string{"."}}, &fakeTool{name: census.Ryl})
	repo, _ := mergeRepo(t, map[string]string{"a.go": "package a\n", "b.yaml": "a: 1\n"})
	stubWorker(t, time.Time{}, errors.New("no Runner.Worker process is among this process's parents"))
	getenv, client := waitAPI(t, 0, http.StatusInternalServerError)
	failedRow, _, r, err := reportIn(t, repo, reportFlags{jobTimeout: 30 * time.Minute}, getenv, client)
	if err != nil || !failedRow || report.Conclusion(r) != report.ConclusionFailure {
		t.Fatalf("failed %v, conclusion %q, err %v: a tool that could not run fails the report", failedRow, report.Conclusion(r), err)
	}
	if row := rowOf(t, r, census.Golangci); row.Status != run.StatusFailed || row.Reason != "could not run: the job's start is unknown, so the time its limit leaves is too" {
		t.Fatalf("golangci-lint row %+v, want FAILED: could not run, naming the unknown start", row)
	}
	if row := rowOf(t, r, census.Ryl); row.Status != run.StatusRan {
		t.Fatalf("ryl row %+v, want ran", row)
	}
}

// TestReportStartsNoProcessWithTheToken: the queue read alone needs GH_TOKEN, so the report takes
// it out of its environment before it starts a tool, git or docker, and still reads the queue
// with it.
func TestReportStartsNoProcessWithTheToken(t *testing.T) {
	seen := "unread"
	look := func(_ context.Context, _ run.Env, side run.Side, _ run.Plan) (run.Result, error) {
		seen = os.Getenv("GH_TOKEN")
		return run.Result{Version: "1.0.0", Inputs: len(side.Files)}, nil
	}
	useTools(t, &fakeTool{name: census.ShellCheck, run: look})
	repo, _ := mergeRepo(t, map[string]string{"a.sh": "echo\n"})
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if _, err := fmt.Fprintf(w, `{"jobs":[{"runner_name":"runner-9","created_at":%q,"started_at":%q}]}`,
			jobStarted.Format(time.RFC3339), jobStarted.Format(time.RFC3339)); err != nil {
			t.Errorf("write jobs response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	for k, v := range map[string]string{
		"GITHUB_API_URL": srv.URL, "GH_TOKEN": "secret", "GITHUB_REPOSITORY": "acme/repo",
		"GITHUB_RUN_ID": "1", "GITHUB_RUN_ATTEMPT": "1", "RUNNER_NAME": "runner-9",
	} {
		t.Setenv(k, v)
	}
	code, stdout, stderr := runQuality(t, "report", "--repo", repo, "--out", t.TempDir())
	if code != 0 {
		t.Fatalf("exit %d, want 0; stdout %q stderr %q", code, stdout, stderr)
	}
	if seen != "" {
		t.Fatalf("a tool ran with GH_TOKEN=%q in its environment, want none", seen)
	}
	if auth != "Bearer secret" {
		t.Fatalf("the queue read sent Authorization %q, want the token", auth)
	}
}

// TestReportMarksACensusEdit: a census edit can move a changed file out of a tool's class and
// turn its base findings Fixed, so the report marks it on its own, apart from the tools'
// configuration files.
func TestReportMarksACensusEdit(t *testing.T) {
	useTools(t, &fakeTool{name: census.ShellCheck})
	repo, _ := mergeRepo(t, map[string]string{".gitattributes": testCensus + "notes/** quality-class=text\n", "a.sh": "echo\n"})
	_, _, r, err := reportIn(t, repo, reportFlags{}, noEnv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !r.CensusChanged || slices.Contains(r.ChangedConfigs, ".gitattributes") {
		t.Fatalf("CensusChanged %v, ChangedConfigs %v; want the census edit marked, and no configuration named for it", r.CensusChanged, r.ChangedConfigs)
	}
}

// waitAPI answers the jobs route with one job on runner "runner-9" that was created at 10:00 and
// waited wait.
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

func TestBusyLimitFailsTheWholeTreeToolsOnly(t *testing.T) {
	useTools(t, &fakeTool{name: census.Golangci, units: []string{"."}}, &fakeTool{name: census.Ryl})
	repo, _ := mergeRepo(t, map[string]string{"a.go": "package a\n", "b.yaml": "a: 1\n"})
	getenv, client := waitAPI(t, 7*time.Minute+12*time.Second, http.StatusOK)
	failedRow, _, r, err := reportIn(t, repo, reportFlags{}, getenv, client)
	if err != nil || !failedRow || report.Conclusion(r) != report.ConclusionFailure {
		t.Fatalf("failed %v, conclusion %q, err %v: a tool that could not run fails the report", failedRow, report.Conclusion(r), err)
	}
	if row := rowOf(t, r, census.Golangci); row.Status != run.StatusFailed || row.Reason != "could not run: the job waited 7m12s for a runner, above the 5m limit" {
		t.Fatalf("golangci-lint row %+v, want FAILED: could not run, naming the wait", row)
	}
	if row := rowOf(t, r, census.Ryl); row.Status != run.StatusRan {
		t.Fatalf("ryl row %+v, want ran: the busy limit sheds only the whole-tree tools", row)
	}
	if list := testgit.Git(t, repo, "worktree", "list", "--porcelain"); strings.Count(list, "worktree ") != 1 {
		t.Fatalf("worktree list %q: no base worktree is made when every whole-tree tool is skipped", list)
	}
}

func TestBusyReadFailureSkipsNothing(t *testing.T) {
	useTools(t, &fakeTool{name: census.Golangci, units: []string{"."}})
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

// TestReportReadsARelativeRepoAsItsAbsolutePath: a tool reads each side's tree from its root, and
// tsc relates the absolute paths its programs list to that root, so `--repo .` gives the tools
// the repository's absolute path.
func TestReportReadsARelativeRepoAsItsAbsolutePath(t *testing.T) {
	var roots []string
	look := func(_ context.Context, _ run.Env, side run.Side, _ run.Plan) (run.Result, error) {
		roots = append(roots, side.Root)
		return run.Result{Version: "1.0.0", Inputs: len(side.Files)}, nil
	}
	useTools(t, &fakeTool{name: census.ShellCheck, run: look})
	repo, _ := mergeRepo(t, map[string]string{"a.sh": "echo\n"})
	t.Chdir(repo)
	code, stdout, stderr := runQuality(t, "report", "--repo", ".", "--out", t.TempDir())
	if code != 0 {
		t.Fatalf("exit %d; stdout %q stderr %q", code, stdout, stderr)
	}
	if len(roots) == 0 || slices.ContainsFunc(roots, func(r string) bool { return !filepath.IsAbs(r) }) {
		t.Fatalf("the tool read the roots %q, want each an absolute path", roots)
	}
}

// TestReportGivesAbsoluteRootsUnderARelativeTMPDIR: os.MkdirTemp under a relative TMPDIR returns
// a relative directory, and the report makes its head and base worktrees in it, so the report
// makes that directory absolute and each tool reads both sides from absolute roots (run.Side).
func TestReportGivesAbsoluteRootsUnderARelativeTMPDIR(t *testing.T) {
	var roots []string
	look := func(_ context.Context, _ run.Env, side run.Side, plan run.Plan) (run.Result, error) {
		roots = append(roots, side.Name+" "+side.Root)
		return run.Result{Version: "1.0.0", Inputs: len(plan.Units)}, nil
	}
	useTools(t, &fakeTool{name: census.Golangci, units: []string{"."}, run: look})
	repo, _ := mergeRepo(t, map[string]string{"a.go": "package a\n"})
	head := testgit.Git(t, repo, "rev-parse", "HEAD")
	// The head is not checked out, so the report makes a worktree of it too.
	testgit.Git(t, repo, "checkout", "-q", "--detach", "HEAD~1")
	out := t.TempDir()
	t.Chdir(repo)
	if err := os.Mkdir("tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", "tmp")
	if _, _, _, err := reportIn(t, repo, reportFlags{head: head, out: out}, noEnv, nil); err != nil {
		t.Fatal(err)
	}
	if len(roots) != 2 || slices.ContainsFunc(roots, func(r string) bool { return !filepath.IsAbs(strings.SplitN(r, " ", 2)[1]) }) {
		t.Fatalf("the tool read the sides %q, want the base and the head each at an absolute root", roots)
	}
}
