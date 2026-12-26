package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const captureCheckJSON = `{"block_id":"c-after","when":"after_merge",
	"compared_with":[{"kind":"branch","branch":"main","merge_commit":"mmm","learned_at":{"at":"2026-12-01T00:00:00Z","kind":"read_at"}}],
	"pass_stands":{"answer":"unknown","reason":"read_failed","subjects":[
		{"basis":{"kind":"pull_request","commit":"aaa","pull_request":7},"answer":"yes","ci":{"run":"check-1","state":"unread","case":"x"}}]},
	"results":[{"id":"r1","commit_sha":"fff","verdict":"pass","created_at":"2026-12-01T00:00:00Z","commit_stands":{"answer":"other_commit"}}]}`

func readCapture(t *testing.T, path string) historyAnswers {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var a historyAnswers
	if err := json.Unmarshal(b, &a); err != nil {
		t.Fatalf("%s is no capture: %v", path, err)
	}
	return a
}

// The capture reads each capture issue of the plan once on each route, in the plan's order, and
// names each read in its User-Agent, capture-<label>/<read id>; it keeps each answer cut to its
// bases, pass, subjects with their CI state and results with where their commits stand, the
// read's not-known items, and, with -fake at -concurrency 1, the fake's requests by dependency
// while the read was in flight: the reads whose Dispatch asked the fake for a commit's pull
// requests hold 1 under commit_pulls, and the others 0. An issue the plan does not capture is not
// read.
func TestTheCaptureReadsEachCaptureIssueOnBothRoutes(t *testing.T) {
	t.Parallel()
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{"acme/widgets"}, Latency: githubfake.LatencyNone})
	if err != nil {
		t.Fatal(err)
	}
	fakeServer := httptest.NewServer(fake)
	t.Cleanup(fakeServer.Close)
	d := newCaptureDispatch(t, fakeServer.URL, func(issue, route string) (int, string) {
		checks := "[]"
		if issue == "HIST-1" {
			checks = "[" + captureCheckJSON + "]"
		}
		if route == historyRouteV1 {
			return http.StatusOK, `{"issue_key":"` + issue + `","checks":` + checks + `}`
		}
		return http.StatusOK, `{"issue":"` + issue + `","items":` + checks + `,"total":1,"limit":200,"offset":0}`
	})
	dir := t.TempDir()
	plan := writeCapturePlan(t, dir)
	out := filepath.Join(dir, "results-history-answers-head.json")
	if err := runResultsHistoryCapture([]string{"-plan", plan, "-url", d.server.URL, "-token-file", filepath.Join(dir, "token"),
		"-label", "head", "-fake", fakeServer.URL, "-out", out}); err != nil {
		t.Fatalf("results-history-capture: %v", err)
	}
	a := readCapture(t, out)
	counts, err := http.Get(fakeServer.URL + githubfake.CountsPath)
	if err != nil {
		t.Fatal(err)
	}
	var counted map[string]int
	var answer struct {
		Dependencies map[string]int `json:"dependencies"`
	}
	err = json.NewDecoder(counts.Body).Decode(&answer)
	_ = counts.Body.Close()
	if counted = answer.Dependencies; err != nil || len(counted) == 0 {
		t.Fatalf("the fake's counts hold no dependency (%v)", err)
	}
	if a.Label != "head" || a.Build != "buildsha" || len(a.Issues) != 2 || a.Issues[0].Key != "HIST-1" || a.Issues[1].Key != "HIST-2" {
		t.Fatalf("the capture is %+v, want label head, build buildsha and HIST-1 then HIST-2", a)
	}
	want := []struct {
		issue, route string
	}{{"HIST-1", historyRouteV1}, {"HIST-1", historyRouteV2}, {"HIST-2", historyRouteV1}, {"HIST-2", historyRouteV2}}
	if len(a.Reads) != len(want) {
		t.Fatalf("the capture holds %d reads, want %d: %+v", len(a.Reads), len(want), a.Reads)
	}
	for i, w := range want {
		r := a.Reads[i]
		agent := fmt.Sprintf("loadgen-results-history/capture-head/%d", i+1)
		if r.ID != int64(i+1) || r.Issue != w.issue || r.Route != w.route || r.Status != http.StatusOK {
			t.Errorf("read %d is %+v, want id %d of %s on %s answered 200", i, r, i+1, w.issue, w.route)
		}
		if got, _ := d.agent(w.issue + " " + w.route); got != agent {
			t.Errorf("the %s read of %s came with User-Agent %q, want %q", w.route, w.issue, got, agent)
		}
		pulls := 0
		if w.issue == "HIST-2" {
			pulls = 1
		}
		if r.Fake == nil || r.Fake[githubfake.DependencyCommitPulls] != pulls || r.Fake[githubfake.DependencyCI] != 0 {
			t.Errorf("read %d (%s %s) records the fake's requests %v, want %d under commit_pulls and none under ci", r.ID, w.issue, w.route, r.Fake, pulls)
		}
		if r.Baseline == nil || r.Baseline[githubfake.DependencyCommitPulls] != 0 {
			t.Errorf("read %d (%s %s) records the baseline %v, want one with no request, since no read was in flight", r.ID, w.issue, w.route, r.Baseline)
		}
		for key := range counted {
			if _, held := r.Fake[key]; !held {
				t.Errorf("read %d records the fake's requests %v, which lack the fake's dependency %q", r.ID, r.Fake, key)
			}
		}
	}
	if _, read := d.agent("HIST-3 " + historyRouteV1); read {
		t.Error("the capture read HIST-3, which the plan does not capture")
	}
	for _, route := range []string{historyRouteV1, historyRouteV2} {
		got := a.Issues[0].Routes[route]
		if got.Status != http.StatusOK || len(got.Checks) != 1 {
			t.Fatalf("HIST-1's %s answer is %+v, want 200 and the one check", route, got)
		}
		c := got.Checks[0]
		if c.BlockID != "c-after" || len(c.ComparedWith) != 1 || c.ComparedWith[0] != (historyBasis{Kind: "branch", Branch: "main", MergeCommit: "mmm"}) ||
			c.PassAnswer != "unknown" || c.PassReason != "read_failed" || len(c.Subjects) != 1 || c.Subjects[0].CIState != "unread" ||
			c.Subjects[0].Basis.Commit != "aaa" || c.Subjects[0].Basis.PullRequest == nil || *c.Subjects[0].Basis.PullRequest != 7 ||
			len(c.Results) != 1 || c.Results[0] != (historyStanding{ID: "r1", Commit: "fff", Answer: "other_commit"}) {
			t.Errorf("HIST-1's %s check is %+v, want the served check cut to its bases, pass, subject and result", route, c)
		}
		if len(a.Issues[1].Routes[route].Checks) != 0 {
			t.Errorf("HIST-2's %s answer holds %+v, want no check", route, a.Issues[1].Routes[route].Checks)
		}
	}
	if a.Reads[0].NotKnown != 2 || len(a.Reads[0].Reasons) != 2 {
		t.Errorf("HIST-1's read holds %d not-known items (%v), want 2: the pass answered unknown and the subject's CI unread", a.Reads[0].NotKnown, a.Reads[0].Reasons)
	}
	spanned := 0
	for _, byToken := range a.Fake {
		for _, n := range byToken {
			spanned += n
		}
	}
	if spanned != 2 {
		t.Errorf("the capture's span records %d requests of the fake (%v), want the 2 its reads of HIST-2 caused", spanned, a.Fake)
	}
}

// With -tally 0 no read records the fake's counts; a read Dispatch refuses keeps its status and
// the refusal as its reason, and no check.
func TestTheCaptureRecordsARefusedReadAndNoDependenciesInParallel(t *testing.T) {
	t.Parallel()
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{"acme/widgets"}, Latency: githubfake.LatencyNone})
	if err != nil {
		t.Fatal(err)
	}
	fakeServer := httptest.NewServer(fake)
	t.Cleanup(fakeServer.Close)
	d := newCaptureDispatch(t, "", func(issue, route string) (int, string) {
		if issue == "HIST-2" {
			return http.StatusInternalServerError, `{"code":"INTERNAL"}`
		}
		return http.StatusOK, `{"checks":[],"items":[]}`
	})
	dir := t.TempDir()
	plan := writeCapturePlan(t, dir)
	out := filepath.Join(dir, "answers.json")
	if err := runResultsHistoryCapture([]string{"-plan", plan, "-url", d.server.URL, "-token-file", filepath.Join(dir, "token"),
		"-label", "before", "-fake", fakeServer.URL, "-tally", "0", "-concurrency", "2", "-out", out}); err != nil {
		t.Fatalf("results-history-capture: %v", err)
	}
	a := readCapture(t, out)
	for _, r := range a.Reads {
		if r.Fake != nil {
			t.Errorf("read %d at -tally 0 records the fake's requests %v, want none", r.ID, r.Fake)
		}
		if r.Issue == "HIST-2" && (r.Status != http.StatusInternalServerError || len(r.Reasons) != 1 || !strings.Contains(r.Reasons[0], "500")) {
			t.Errorf("the refused read %+v keeps no status 500 with the refusal as its reason", r)
		}
	}
	if got := a.Issues[1].Routes[historyRouteV1]; got.Status != http.StatusInternalServerError || len(got.Checks) != 0 {
		t.Errorf("HIST-2's refused answer is %+v, want 500 and no check", got)
	}
	if got, _ := d.agent("HIST-2 " + historyRouteV2); !strings.HasPrefix(got, "loadgen-results-history/capture-before/") {
		t.Errorf("the before capture's read came with User-Agent %q, want loadgen-results-history/capture-before/<id>", got)
	}
}

// A capture refuses a label that is none of the three, and a fake that counts no request by
// dependency: an older fake would leave every read's dependencies 0, a clean answer the capture
// could not have seen fail.
func TestTheCaptureRefusesAnUnknownLabelAndAFakeWithoutDependencies(t *testing.T) {
	t.Parallel()
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"started":"2026-12-01T00:00:00Z","requests":{},"unhandled":0,"installations":{}}`)
	}))
	t.Cleanup(old.Close)
	d := newCaptureDispatch(t, "", func(string, string) (int, string) { return http.StatusOK, `{"checks":[]}` })
	dir := t.TempDir()
	plan := writeCapturePlan(t, dir)
	args := func(label, fake string) []string {
		return []string{"-plan", plan, "-url", d.server.URL, "-token-file", filepath.Join(dir, "token"), "-label", label, "-fake", fake, "-out", filepath.Join(dir, "out.json")}
	}
	if err := runResultsHistoryCapture(args("after", old.URL)); err == nil || !strings.Contains(err.Error(), "-label") {
		t.Errorf("the label after gave %v, want a refusal naming -label", err)
	}
	if err := runResultsHistoryCapture(args("main", old.URL)); err == nil || !strings.Contains(err.Error(), "by dependency") {
		t.Errorf("a fake whose counts hold no dependencies gave %v, want a refusal naming them", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out.json")); err == nil {
		t.Error("a refused capture wrote its file")
	}
}

// A check counts as not known where an answer is unknown, a subject's CI is unread, or the check
// compared nothing because a read failed or its repository is unreadable; a check that compared
// nothing because its work has not merged, or because it has no pull request or branch, answers
// that and is known.
func TestNotKnownOfCountsUnknownAnswersAndFailedComparisonsAlone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		check historyCheck
		want  int
	}{
		{"not merged", historyCheck{BlockID: "b", ComparedNothing: "not_merged", PassAnswer: "no"}, 0},
		{"no pull request", historyCheck{BlockID: "b", ComparedNothing: "no_pull_request_or_branch", PassAnswer: "no"}, 0},
		{"a failed read", historyCheck{BlockID: "b", ComparedNothing: "read_failed", PassAnswer: "unknown"}, 2},
		{"an unreadable repository", historyCheck{BlockID: "b", ComparedNothing: "repository_unreadable", PassAnswer: "no"}, 1},
		{"an unknown subject with unread CI", historyCheck{BlockID: "b", PassAnswer: "no", Subjects: []historySubject{{Answer: "unknown", CIState: "unread"}}}, 2},
		{"an unknown result", historyCheck{BlockID: "b", PassAnswer: "yes", Results: []historyStanding{{ID: "r", Answer: "unknown", Reason: "not_recorded"}, {ID: "s", Answer: "at_basis"}}}, 1},
	} {
		if n, reasons := notKnownOf(historyRouteAnswer{Status: 200, Checks: []historyCheck{c.check}}); n != c.want || len(reasons) != c.want {
			t.Errorf("%s: %d not known (%v), want %d", c.name, n, reasons, c.want)
		}
	}
}

// With -tally 1 the first read alone runs with the fake's counts and a baseline; the others run
// with neither.
func TestTheCaptureTalliesTheFirstReadsAlone(t *testing.T) {
	t.Parallel()
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{"acme/widgets"}, Latency: githubfake.LatencyNone})
	if err != nil {
		t.Fatal(err)
	}
	fakeServer := httptest.NewServer(fake)
	t.Cleanup(fakeServer.Close)
	d := newCaptureDispatch(t, fakeServer.URL, func(string, string) (int, string) { return http.StatusOK, `{"checks":[],"items":[]}` })
	dir := t.TempDir()
	plan := writeCapturePlan(t, dir)
	out := filepath.Join(dir, "answers.json")
	if err := runResultsHistoryCapture([]string{"-plan", plan, "-url", d.server.URL, "-token-file", filepath.Join(dir, "token"),
		"-label", "head", "-fake", fakeServer.URL, "-tally", "1", "-concurrency", "3", "-out", out}); err != nil {
		t.Fatalf("results-history-capture: %v", err)
	}
	for _, r := range readCapture(t, out).Reads {
		if tallied := r.ID == 1; tallied != (r.Fake != nil) || tallied != (r.Baseline != nil) {
			t.Errorf("read %d records the fake's requests %v and the baseline %v, want both on read 1 alone", r.ID, r.Fake, r.Baseline)
		}
	}
}
