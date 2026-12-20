package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fixtureenv"
)

// namedChangeRepo is a git repository of the test's own: a base commit, a change commit on it, a
// build commit on the change, which holds it, and a build commit on the base beside it, which
// lacks it. The test process's GIT_* variables are taken out first, and the machine's and the
// user's configuration with them, so neither the fixture's git nor the judge's reads a pod's
// repository or its settings.
func namedChangeRepo(t *testing.T) (dir, change, holds, lacks string) {
	t.Helper()
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "GIT_") {
			fixtureenv.Unset(t, name)
		}
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	dir = t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=loadgen test", "-c", "user.email=loadgen@example.com", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "base")
	base := git("rev-parse", "HEAD")
	git("commit", "-q", "--allow-empty", "-m", "change")
	change = git("rev-parse", "HEAD")
	git("commit", "-q", "--allow-empty", "-m", "build on the change")
	holds = git("rev-parse", "HEAD")
	git("checkout", "-q", "-b", "beside", base)
	git("commit", "-q", "--allow-empty", "-m", "build beside the change")
	lacks = git("rev-parse", "HEAD")
	return dir, change, holds, lacks
}

// issueCreateChange is a named change of the issue create route, with no commit yet.
var issueCreateChange = namedChange{Name: "example/dispatch#1", Link: "https://example.com/dispatch/pull/1",
	Summary: "adds a row trigger on issues.", Routes: []string{"POST /api/v1/issues"}}

// issueCreateLacked is what each line of the issue create route says where the build lacks
// issueCreateChange.
const issueCreateLacked = "the build's commit lacks example/dispatch#1 (https://example.com/dispatch/pull/1): adds a row trigger on issues."

// namedChangeWindow is a window of three routes over 1,000 a day, each of a family and kind of its
// own: the issue create route (other, write), the issue read (issue-read, read) and an issue's
// comment write (comments, write), with each family's request lines.
func namedChangeWindow() judgeInput {
	delta := map[string]float64{}
	for _, r := range []struct{ method, route string }{{"POST", "/api/v1/issues"}, {"GET", "/api/v1/issues/{key}"}, {"POST", "/api/v1/issues/{key}/comments"}} {
		httpObs(delta, r.method, r.route, "2xx", slices.Repeat([]float64{0.1}, 100)...)
	}
	return judgeInput{Window: windowSeries{Delta: delta},
		Families: []routeClass{{familyOther, kindWrite}, {familyIssueRead, kindRead}, {familyComments, kindWrite}},
		RouteDaily: map[string]int64{"POST /api/v1/issues": 5000, "GET /api/v1/issues/{key}": 5000,
			"POST /api/v1/issues/{key}/comments": 5000},
		RequestLineP95: map[routeFamily]float64{familyOther: 0.1, familyIssueRead: 0.1, familyComments: 0.1},
	}
}

// namingChange are the ids of the measures whose reason names the change name.
func namingChange(measures []measure, name string) []string {
	var ids []string
	for _, m := range measures {
		if strings.Contains(m.Reason, name) {
			ids = append(ids, m.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

// TestEachLineOfARouteOfANamedChangeTheBuildLacksSaysSo: where git finds the change's commit no
// ancestor of the build's commit, each line of the change's route, every statistic of it, and each
// line of the family and kind and of the family that route is of says the build lacks the change,
// with its name, link and what it changes; no line of another route or family says anything of it.
func TestEachLineOfARouteOfANamedChangeTheBuildLacksSaysSo(t *testing.T) {
	repo, change, _, lacks := namedChangeRepo(t)
	c := issueCreateChange
	c.Commit = change
	in := namedChangeWindow()
	held, err := namedChangesHeld(context.Background(), repo, lacks, []namedChange{c})
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 || held[0].Held || held[0].Commit != change || held[0].BuildCommit != lacks {
		t.Fatalf("the named changes held %+v, want the change lacked, with its commit and the build's", held)
	}
	in.NamedChanges = held
	ms := runJudgeMeasures(in)
	want := []string{
		"family.other.write.5xx_count", "family.other.write.5xx_rate", "family.other.write.count",
		"family.other.write.p50", "family.other.write.p95", "family.other.write.p99",
		"route.POST /api/v1/issues.5xx_count", "route.POST /api/v1/issues.5xx_rate", "route.POST /api/v1/issues.count",
		"route.POST /api/v1/issues.p50", "route.POST /api/v1/issues.p95", "route.POST /api/v1/issues.p99",
		"series.agreement.other.p95",
	}
	if got := namingChange(ms, c.Name); !slices.Equal(got, want) {
		t.Errorf("the lines naming the lacked change are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, id := range want {
		if m := measureByID(t, ms, id); !strings.Contains(m.Reason, issueCreateLacked) {
			t.Errorf("%s says %q, want %q", id, m.Reason, issueCreateLacked)
		}
	}
}

// TestNoLineSaysAnythingOfANamedChangeTheBuildHolds: where git finds the change's commit an
// ancestor of the build's commit, the build holds the change and no line names it.
func TestNoLineSaysAnythingOfANamedChangeTheBuildHolds(t *testing.T) {
	repo, change, holds, _ := namedChangeRepo(t)
	c := issueCreateChange
	c.Commit = change
	in := namedChangeWindow()
	held, err := namedChangesHeld(context.Background(), repo, holds, []namedChange{c})
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 || !held[0].Held {
		t.Fatalf("the named changes held %+v, want the change held", held)
	}
	in.NamedChanges = held
	if got := namingChange(runJudgeMeasures(in), c.Name); len(got) != 0 {
		t.Errorf("a build that holds the change has lines naming it: %s", strings.Join(got, ", "))
	}
}

// TestANamedChangeWhoseAncestryGitCannotTellIsRefused: a change commit git does not know, a
// directory that is no repository and a run that names no build commit each refuse the named
// changes, naming the entry and, where git ran, git's own words, never reading the change as held
// or lacked.
func TestANamedChangeWhoseAncestryGitCannotTellIsRefused(t *testing.T) {
	repo, change, holds, _ := namedChangeRepo(t)
	for _, c := range []struct {
		name, repo, commit, build, words string
	}{
		{"a commit git does not know", repo, "0123456789abcdef0123456789abcdef01234567", holds, "Not a valid commit name"},
		{"no repository", t.TempDir(), change, holds, "not a git repository"},
		{"no build commit", repo, change, "", "names no Dispatch build commit"},
	} {
		entry := issueCreateChange
		entry.Commit = c.commit
		held, err := namedChangesHeld(context.Background(), c.repo, c.build, []namedChange{entry})
		if err == nil || !strings.Contains(err.Error(), entry.Name) || !strings.Contains(err.Error(), c.words) {
			t.Errorf("%s: answered %+v, %v; want a refusal naming %s and %q", c.name, held, err, entry.Name, c.words)
		}
	}
}

// TestANamedChangesFileWithAnIncompleteEntryIsRefused: an entry with no commit, no routes, or a
// route that is not a method and a pattern is refused, naming the entry, and so is a file that is
// not a list of entries; a whole entry reads as written.
func TestANamedChangesFileWithAnIncompleteEntryIsRefused(t *testing.T) {
	whole := `{"name": "example/dispatch#1", "link": "https://example.com/dispatch/pull/1", "commit": "abc", "summary": "adds a trigger.", "routes": ["POST /api/v1/issues"]}`
	for _, c := range []struct{ name, text, want string }{
		{"no commit", `[{"name": "example/dispatch#1", "link": "l", "summary": "s", "routes": ["POST /api/v1/issues"]}]`, "example/dispatch#1"},
		{"no routes", `[{"name": "example/dispatch#1", "link": "l", "commit": "abc", "summary": "s"}]`, "example/dispatch#1"},
		{"a route with no method", `[{"name": "example/dispatch#1", "link": "l", "commit": "abc", "summary": "s", "routes": ["/api/v1/issues"]}]`, "/api/v1/issues"},
		{"no list", whole, "a list of named changes"},
	} {
		path := filepath.Join(t.TempDir(), "named-changes.json")
		if err := os.WriteFile(path, []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := readNamedChanges(path); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: read %+v, %v; want a refusal naming %q", c.name, got, err, c.want)
		}
	}
	path := filepath.Join(t.TempDir(), "named-changes.json")
	if err := os.WriteFile(path, []byte("["+whole+"]"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readNamedChanges(path)
	want := []namedChange{{Name: "example/dispatch#1", Link: "https://example.com/dispatch/pull/1", Commit: "abc", Summary: "adds a trigger.", Routes: []string{"POST /api/v1/issues"}}}
	if err != nil || len(got) != 1 || !slices.Equal(got[0].Routes, want[0].Routes) || got[0].Name != want[0].Name || got[0].Commit != want[0].Commit || got[0].Summary != want[0].Summary || got[0].Link != want[0].Link {
		t.Errorf("a whole entry reads as %+v, %v; want %+v", got, err, want)
	}
}

// TestLoadgenJudgeNamesEachNamedChangeAndLabelsItsLinesOnREPORTmd: loadgen judge -named-changes
// with -repo reads each change's ancestry against the run's Dispatch commit (judge-input.json's
// run.server_commit): REPORT.md and report.json name the change, its commit, the build's commit and
// that the build lacks it, and REPORT.md's line of its route gives the reason while the line of
// another route gives none. A change commit git does not know ends the judge with its input
// status, naming the change and git's words, and writes no report.
func TestLoadgenJudgeNamesEachNamedChangeAndLabelsItsLinesOnREPORTmd(t *testing.T) {
	repo, change, _, lacks := namedChangeRepo(t)
	in := namedChangeWindow()
	step := t.TempDir()
	writeJudgeStepJSON(t, step, judgeInputFile, judgeInputJSON{Run: reportRun{RunID: "tenfold", ServerCommit: lacks},
		Window: in.Window, Families: in.Families, RouteDaily: in.RouteDaily})
	c := issueCreateChange
	c.Commit = change
	changes := filepath.Join(t.TempDir(), "named-changes.json")
	writeJudgeStepJSON(t, filepath.Dir(changes), filepath.Base(changes), []namedChange{c})

	var stdout, stderr bytes.Buffer
	code, _ := runLoadgen([]string{"judge", "-step", step, "-named-changes", changes, "-repo", repo}, &stdout, &stderr)
	if code != exitAllPass && code != exitFailed && code != exitUnmeasured {
		t.Fatalf("loadgen judge exits %d, want a verdict (stderr %q)", code, &stderr)
	}
	md, err := os.ReadFile(filepath.Join(step, reportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	row := func(id string) string {
		for line := range strings.Lines(string(md)) {
			if strings.HasPrefix(line, "| "+id+" |") {
				return line
			}
		}
		t.Fatalf("REPORT.md has no row of %s:\n%s", id, md)
		return ""
	}
	if r := row("route.POST /api/v1/issues.p95"); !strings.Contains(r, issueCreateLacked) {
		t.Errorf("REPORT.md's row of the change's route does not say the build lacks it: %q", r)
	}
	if r := row("route.GET /api/v1/issues/{key}.p95"); strings.Contains(r, c.Name) {
		t.Errorf("REPORT.md's row of another route names the change: %q", r)
	}
	header, _, _ := strings.Cut(string(md), "| measure |")
	named := false
	for line := range strings.Lines(header) {
		named = named || (strings.Contains(line, c.Name) && strings.Contains(line, change) && strings.Contains(line, lacks) && strings.Contains(line, "lacks"))
	}
	if !named {
		t.Errorf("REPORT.md's header gives no line naming %s, its commit, the build's commit and that the build lacks it:\n%s", c.Name, header)
	}
	var rep report
	b, err := os.ReadFile(filepath.Join(step, reportFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	if got := rep.Run.NamedChanges; len(got) != 1 || got[0].Name != c.Name || got[0].Link != c.Link || got[0].Commit != change || got[0].BuildCommit != lacks || got[0].Held {
		t.Errorf("report.json's run names the changes %+v, want %s lacked, with its commit %s and the build's %s", got, c.Name, change, lacks)
	}

	unknown := c
	unknown.Commit = "0123456789abcdef0123456789abcdef01234567"
	writeJudgeStepJSON(t, filepath.Dir(changes), filepath.Base(changes), []namedChange{unknown})
	refused := t.TempDir()
	stdout.Reset()
	stderr.Reset()
	code, _ = runLoadgen([]string{"judge", "-step", step, "-out", refused, "-named-changes", changes, "-repo", repo}, &stdout, &stderr)
	if code != exitJudgeInputError || !strings.Contains(stderr.String(), c.Name) || !strings.Contains(stderr.String(), "Not a valid commit name") {
		t.Errorf("a change commit git does not know: exit %d, stderr %q; want %d naming %s and git's words", code, &stderr, exitJudgeInputError, c.Name)
	}
	if _, err := os.Stat(filepath.Join(refused, reportFile)); !os.IsNotExist(err) {
		t.Errorf("a refused run wrote %s (%v)", reportFile, err)
	}
}

// TestTheSizingSaysWhichNamedChangesItsFamiliesLack: the sizing's family lines carry the reason of
// the judge's family measures, so the family of a route of a change the build lacks says so in the
// Sizing section, and no other family does; the section names each change, its commit, the build's
// commit and whether the build holds it.
func TestTheSizingSaysWhichNamedChangesItsFamiliesLack(t *testing.T) {
	repo, change, _, lacks := namedChangeRepo(t)
	in := sizingRunInput()
	in.Families = []routeClass{{familyComments, kindWrite}, {familyIssueRead, kindRead}}
	httpObs(in.Window.Delta, "POST", "/api/v1/issues/{key}/comments", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	httpObs(in.Window.Delta, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	c := issueCreateChange
	c.Commit, c.Routes = change, []string{"POST /api/v1/issues/{key}/comments"}
	held, err := namedChangesHeld(context.Background(), repo, lacks, []namedChange{c})
	if err != nil {
		t.Fatal(err)
	}
	in.NamedChanges = held
	s := reportOf(in, reportRun{ServerCommit: lacks}, runJudgeMeasures(in)).Sizing
	for _, f := range s.Families {
		if lacked := strings.Contains(f.Reason, issueCreateLacked); lacked != strings.HasPrefix(f.ID, "family.comments.write.") {
			t.Errorf("the sizing's %s says %q", f.ID, f.Reason)
		}
	}
	var b strings.Builder
	renderSizingMarkdown(&b, s)
	section := b.String()
	if !strings.Contains(section, "family.comments.write.p95 pass ("+issueCreateLacked+")") || strings.Contains(section, "family.issue-read.read.p95 pass (") {
		t.Errorf("the Sizing section's families do not say which lacks the change:\n%s", section)
	}
	named := false
	for line := range strings.Lines(section) {
		named = named || (strings.Contains(line, c.Name) && strings.Contains(line, change) && strings.Contains(line, lacks) && strings.Contains(line, "lacks"))
	}
	if !named {
		t.Errorf("the Sizing section gives no line naming %s, its commit, the build's commit and that the build lacks it:\n%s", c.Name, section)
	}
}
