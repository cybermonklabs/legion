package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/fixtureenv"
)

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

var issueCreateChange = namedChange{Name: "example/dispatch#1", Link: "https://example.com/dispatch/pull/1",
	Summary: "adds a row trigger on issues.", Routes: []string{"POST /api/v1/issues"}}

const issueCreateLacked = "the build's commit lacks example/dispatch#1 (https://example.com/dispatch/pull/1): adds a row trigger on issues."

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
//
//nolint:paralleltest // it sets environment variables of the whole process (namedChangeRepo, t.Setenv at judge_changes_test.go:29).
func TestEachLineOfARouteOfANamedChangeTheBuildLacksSaysSo(t *testing.T) {
	repo, change, _, lacks := namedChangeRepo(t)
	c := issueCreateChange
	c.Commit = change
	in := namedChangeWindow()
	held, err := namedChangesHeld(context.Background(), repo, reportRun{ServerCommit: lacks}, []namedChange{c})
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
//
//nolint:paralleltest // it sets environment variables of the whole process (namedChangeRepo, t.Setenv at judge_changes_test.go:29).
func TestNoLineSaysAnythingOfANamedChangeTheBuildHolds(t *testing.T) {
	repo, change, holds, _ := namedChangeRepo(t)
	c := issueCreateChange
	c.Commit = change
	in := namedChangeWindow()
	held, err := namedChangesHeld(context.Background(), repo, reportRun{ServerCommit: holds}, []namedChange{c})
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
// changes, naming the entry and, where git ran, git's own words, and where the run says why it
// names no commit, that; never reading the change as held or lacked.
//
//nolint:paralleltest // it sets environment variables of the whole process (namedChangeRepo, t.Setenv at judge_changes_test.go:29).
func TestANamedChangeWhoseAncestryGitCannotTellIsRefused(t *testing.T) {
	repo, change, holds, _ := namedChangeRepo(t)
	const unread = "images.json names no build of sha256:aa, the image the Dispatch pods ran"
	for _, c := range []struct {
		name, repo, commit string
		run                reportRun
		words              []string
	}{
		{"a commit git does not know", repo, "0123456789abcdef0123456789abcdef01234567", reportRun{ServerCommit: holds}, []string{"Not a valid commit name"}},
		{"no repository", t.TempDir(), change, reportRun{ServerCommit: holds}, []string{"not a git repository"}},
		{"no build commit", repo, change, reportRun{}, []string{"names no Dispatch build commit"}},
		{"no build commit, and why", repo, change, reportRun{ServerCommitUnread: unread}, []string{"names no Dispatch build commit", unread}},
	} {
		entry := issueCreateChange
		entry.Commit = c.commit
		held, err := namedChangesHeld(context.Background(), c.repo, c.run, []namedChange{entry})
		if err == nil || !strings.Contains(err.Error(), entry.Name) {
			t.Errorf("%s: answered %+v, %v; want a refusal naming %s", c.name, held, err, entry.Name)
			continue
		}
		for _, w := range c.words {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: the refusal %q does not name %q", c.name, err, w)
			}
		}
	}
}

// TestANamedChangesFileWithAnIncompleteEntryIsRefused: an entry with no commit, no routes, or a
// route that is not a method and a pattern is refused, naming the entry, and so is a file that is
// not a list of entries; a whole entry reads as written.
func TestANamedChangesFileWithAnIncompleteEntryIsRefused(t *testing.T) {
	t.Parallel()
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
//
//nolint:paralleltest // it sets environment variables of the whole process (namedChangeRepo, t.Setenv at judge_changes_test.go:29).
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
	facts := filepath.Join(t.TempDir(), "facts.json")
	for name, held := range map[string]map[string]bool{"": {change: false}, "commit": {lacks: false}} {
		writeJudgeStepJSON(t, filepath.Dir(facts), filepath.Base(facts), campaignFacts{Schema: campaignFactsSchema, ServerCommit: lacks, NamedChanges: held})
		again := t.TempDir()
		stdout.Reset()
		stderr.Reset()
		code, _ := runLoadgen([]string{"judge", "-step", step, "-out", again, "-named-changes", changes, "-facts", facts}, &stdout, &stderr)
		if name != "" {
			if code != exitJudgeInputError || !strings.Contains(stderr.String(), c.Name) || !strings.Contains(stderr.String(), "campaign-facts") {
				t.Errorf("facts that say nothing of the change: exit %d, stderr %q; want %d naming %s and campaign-facts", code, &stderr, exitJudgeInputError, c.Name)
			}
			continue
		}
		var fromFacts report
		text, err := os.ReadFile(filepath.Join(again, reportFile))
		if err == nil {
			err = json.Unmarshal(text, &fromFacts)
		}
		if err != nil || !reflect.DeepEqual(fromFacts.Run.NamedChanges, rep.Run.NamedChanges) || !reflect.DeepEqual(fromFacts.Measures, rep.Measures) {
			t.Errorf("the judge names the changes %+v (%v) by a file of facts, and %+v by the repository, or gives other measures", fromFacts.Run.NamedChanges, err, rep.Run.NamedChanges)
		}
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

// TestLoadgenJudgeReadsNamedChangesAgainstTheImageTheDispatchPodsRan: loadgen judge-input over a
// cluster step, whose meta.json names no Dispatch build record, names as the server's commit the
// build images.json maps to the image its Dispatch pods ran; loadgen judge -named-changes then
// judges the change against that commit, and report.json's run names the commit and the image's
// digest. Where images.json names no build of that image, the judge refuses the change, naming the
// image, and writes no report.
//
//nolint:paralleltest // it sets environment variables of the whole process (namedChangeRepo, t.Setenv at judge_changes_test.go:29).
func TestLoadgenJudgeReadsNamedChangesAgainstTheImageTheDispatchPodsRan(t *testing.T) {
	repo, change, _, lacks := namedChangeRepo(t)
	c := issueCreateChange
	c.Commit = change
	changes := filepath.Join(t.TempDir(), "named-changes.json")
	writeJudgeStepJSON(t, filepath.Dir(changes), filepath.Base(changes), []namedChange{c})
	pods := []map[string]any{podOfImage("dispatch-a", "dispatch", digestRan, "")}
	judge := func(t *testing.T, images map[string]string, out string) (int, string) {
		t.Helper()
		step := judgeInputFixture(t)
		writeClusterBuild(t, step, lacks, pods, pods, images)
		var stdout, stderr bytes.Buffer
		if code, _ := runLoadgen([]string{"judge-input", "-step", step}, &stdout, &stderr); code != 0 {
			t.Fatalf("loadgen judge-input exits %d: %s", code, &stderr)
		}
		code, _ := runLoadgen([]string{"judge", "-step", step, "-out", out, "-named-changes", changes, "-repo", repo}, &stdout, &stderr)
		return code, stderr.String()
	}

	out := t.TempDir()
	code, stderr := judge(t, map[string]string{lacks: "ghcr.io/example/envoy@" + digestRan}, out)
	if code != exitAllPass && code != exitFailed && code != exitUnmeasured {
		t.Fatalf("loadgen judge exits %d, want a verdict (stderr %q)", code, stderr)
	}
	var rep report
	b, err := os.ReadFile(filepath.Join(out, reportFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Run.ServerCommit != lacks || rep.Run.ServerImageDigest != digestRan {
		t.Errorf("report.json's run names server_commit %q and server_image_digest %q, want %s and %s", rep.Run.ServerCommit, rep.Run.ServerImageDigest, lacks, digestRan)
	}
	if got := rep.Run.NamedChanges; len(got) != 1 || got[0].BuildCommit != lacks || got[0].Held {
		t.Errorf("report.json's run names the changes %+v, want %s lacked by the build %s", got, c.Name, lacks)
	}

	refused := t.TempDir()
	code, stderr = judge(t, map[string]string{"0123456789abcdef0123456789abcdef01234567": "ghcr.io/example/envoy@" + digestOther}, refused)
	if code != exitJudgeInputError || !strings.Contains(stderr, c.Name) || !strings.Contains(stderr, digestRan) || !strings.Contains(stderr, "images.json") {
		t.Errorf("images.json naming no build of the image the pods ran: exit %d, stderr %q; want %d naming %s, %s and images.json", code, stderr, exitJudgeInputError, c.Name, digestRan)
	}
	if _, err := os.Stat(filepath.Join(refused, reportFile)); !os.IsNotExist(err) {
		t.Errorf("a refused run wrote %s (%v)", reportFile, err)
	}
}

// TestTheSizingSaysWhichNamedChangesItsFamiliesLack: the sizing's family lines carry the reason of
// the judge's family measures, so the family of a route of a change the build lacks says so in the
// Sizing section, and no other family does; the section names each change, its commit, the build's
// commit and whether the build holds it.
//
//nolint:paralleltest // it sets environment variables of the whole process (namedChangeRepo, t.Setenv at judge_changes_test.go:29).
func TestTheSizingSaysWhichNamedChangesItsFamiliesLack(t *testing.T) {
	repo, change, _, lacks := namedChangeRepo(t)
	in := sizingRunInput()
	in.Families = []routeClass{{familyComments, kindWrite}, {familyIssueRead, kindRead}}
	httpObs(in.Window.Delta, "POST", "/api/v1/issues/{key}/comments", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	httpObs(in.Window.Delta, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	c := issueCreateChange
	c.Commit, c.Routes = change, []string{"POST /api/v1/issues/{key}/comments"}
	held, err := namedChangesHeld(context.Background(), repo, reportRun{ServerCommit: lacks}, []namedChange{c})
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
