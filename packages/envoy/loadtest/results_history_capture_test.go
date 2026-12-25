package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const captureCheckJSON = `{"block_id":"c-after","when":"after_merge",
	"compared_with":[{"kind":"branch","branch":"main","merge_commit":"mmm","learned_at":{"at":"2026-12-01T00:00:00Z","kind":"read_at"}}],
	"pass_stands":{"answer":"unknown","reason":"read_failed","subjects":[
		{"basis":{"kind":"pull_request","commit":"aaa","pull_request":7},"answer":"yes","ci":{"run":"check-1","state":"unread","case":"x"}}]},
	"results":[{"id":"r1","commit_sha":"fff","verdict":"pass","created_at":"2026-12-01T00:00:00Z","commit_stands":{"answer":"other_commit"}}]}`

type captureDispatch struct {
	mu     sync.Mutex
	agents map[string]string
	server *httptest.Server
}

func (d *captureDispatch) agent(key string) (string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ua, read := d.agents[key]
	return ua, read
}

func newCaptureDispatch(t *testing.T, fakeURL string, answer func(issue, route string) (int, string)) *captureDispatch {
	t.Helper()
	d := &captureDispatch{agents: map[string]string{}}
	d.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			_, _ = fmt.Fprint(w, `{"ok":true,"commit":"buildsha"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if len(parts) != 5 || parts[2] != "issues" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		route := map[string]string{"v1/results": historyRouteV1, "v2/checks": historyRouteV2}[parts[1]+"/"+parts[4]]
		if route == "" || (route == historyRouteV2) != (r.URL.RawQuery == "limit=200") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		d.mu.Lock()
		d.agents[parts[3]+" "+route] = r.Header.Get("User-Agent")
		d.mu.Unlock()
		if parts[3] == "HIST-2" && fakeURL != "" {
			resp, err := http.Get(fakeURL + "/repos/acme/widgets/commits/" + strings.Repeat("a", 40) + "/pulls")
			if err == nil {
				_ = resp.Body.Close()
			}
		}
		status, body := answer(parts[3], route)
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(d.server.Close)
	return d
}

func writeCapturePlan(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "plan.json")
	writeJudgeStepJSON(t, dir, "plan.json", resultsHistoryPlan{Schema: resultsHistorySchema, Issues: []historyIssue{
		{Key: "HIST-1", Class: historyClassFed, Repo: "acme/widgets", Capture: true},
		{Key: "HIST-2", Class: historyClassFill, Repo: "acme/widgets", Capture: true},
		{Key: "HIST-3", Class: historyClassLeftOut, Repo: "acme/widgets"},
	}, History: githubfake.History{Repositories: []githubfake.RepositoryHistory{{
		Repository: "acme/widgets", DefaultBranch: "main", Branches: map[string]string{"main": strings.Repeat("a", 40)},
		Commits: []githubfake.Commit{{SHA: strings.Repeat("a", 40), Message: "root"}},
	}}}})
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("fixture-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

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
// read's not-known items, and, with -fake, each read's span and quiet brackets as sequence
// numbers of the fake's request log, with the log's rows over them: the reads whose Dispatch
// asked the fake for a commit's pull requests hold that request in their span, and the others
// hold nothing there. An issue the plan does not capture is not read.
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
	if a.Label != "head" || a.Build != "buildsha" || len(a.Issues) != 2 || a.Issues[0].Key != "HIST-1" || a.Issues[1].Key != "HIST-2" {
		t.Fatalf("the capture is %+v, want label head, build buildsha and HIST-1 then HIST-2", a)
	}
	want := []struct {
		issue, route string
	}{{"HIST-1", historyRouteV1}, {"HIST-1", historyRouteV2}, {"HIST-2", historyRouteV1}, {"HIST-2", historyRouteV2}}
	if len(a.Reads) != len(want) {
		t.Fatalf("the capture holds %d reads, want %d: %+v", len(a.Reads), len(want), a.Reads)
	}
	rows := map[int64]githubfake.RequestRecord{}
	for _, r := range a.Requests {
		rows[r.Seq] = r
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
		s := r.Serial
		if s == nil || s.BeforeFrom > s.From || s.From > s.To || s.To > s.AfterTo || s.Bracket <= 0 {
			t.Fatalf("read %d (%s %s) records the serial span %+v, want its brackets and span in order", r.ID, w.issue, w.route, s)
		}
		var spanned, bracketed []string
		for seq := s.BeforeFrom + 1; seq <= s.AfterTo; seq++ {
			row, held := rows[seq]
			if !held {
				t.Errorf("read %d records the span %d to %d, and the capture holds no request %d", r.ID, s.BeforeFrom+1, s.AfterTo, seq)
				continue
			}
			if seq > s.From && seq <= s.To {
				spanned = append(spanned, row.Dependency+" "+row.Path)
				continue
			}
			bracketed = append(bracketed, row.Dependency+" "+row.Path)
		}
		pulls := 0
		if w.issue == "HIST-2" {
			pulls = 1
		}
		if len(spanned) != pulls || (pulls == 1 && !strings.Contains(spanned[0], githubfake.DependencyCommitPulls)) {
			t.Errorf("read %d (%s %s) spans the fake's requests %v, want %d, under commit_pulls", r.ID, w.issue, w.route, spanned, pulls)
		}
		if len(bracketed) != 0 {
			t.Errorf("read %d (%s %s) holds the requests %v in its quiet brackets, want none, since no read was in flight", r.ID, w.issue, w.route, bracketed)
		}
	}
	if _, read := d.agent("HIST-3 " + historyRouteV1); read {
		t.Error("the capture read HIST-3, which the plan does not capture")
	}
	for _, route := range []string{historyRouteV1, historyRouteV2} {
		got := a.Issues[0].Routes[route]
		if got.Status != http.StatusOK || got.ParseError != "" || len(got.Checks) != 1 {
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
}

// An answer that is no results read keeps its body's fault as the route's parse_error, and the
// read's reason; a read Dispatch refuses keeps its status and the refusal as its reason, and no
// check. With -serial 0 no read records a span of the fake's log.
func TestTheCaptureRecordsARefusedReadAndAnUnparseableBody(t *testing.T) {
	t.Parallel()
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{"acme/widgets"}, Latency: githubfake.LatencyNone})
	if err != nil {
		t.Fatal(err)
	}
	fakeServer := httptest.NewServer(fake)
	t.Cleanup(fakeServer.Close)
	d := newCaptureDispatch(t, "", func(issue, route string) (int, string) {
		switch {
		case issue == "HIST-2":
			return http.StatusInternalServerError, `{"code":"INTERNAL"}`
		case issue == "HIST-1" && route == historyRouteV2:
			return http.StatusOK, `{"issue":"HIST-1","total":1}`
		}
		return http.StatusOK, `{"checks":[],"items":[]}`
	})
	dir := t.TempDir()
	plan := writeCapturePlan(t, dir)
	out := filepath.Join(dir, "answers.json")
	if err := runResultsHistoryCapture([]string{"-plan", plan, "-url", d.server.URL, "-token-file", filepath.Join(dir, "token"),
		"-label", "before", "-fake", fakeServer.URL, "-serial", "0", "-concurrency", "2", "-out", out}); err != nil {
		t.Fatalf("results-history-capture: %v", err)
	}
	a := readCapture(t, out)
	for _, r := range a.Reads {
		if r.Serial != nil {
			t.Errorf("read %d at -serial 0 records the span %+v, want none", r.ID, r.Serial)
		}
		if r.Issue == "HIST-2" && (r.Status != http.StatusInternalServerError || len(r.Reasons) != 1 || !strings.Contains(r.Reasons[0], "500")) {
			t.Errorf("the refused read %+v keeps no status 500 with the refusal as its reason", r)
		}
	}
	if len(a.Requests) != 0 {
		t.Errorf("the capture at -serial 0 holds %d requests of the fake's log, want none", len(a.Requests))
	}
	if got := a.Issues[1].Routes[historyRouteV1]; got.Status != http.StatusInternalServerError || got.ParseError != "" || len(got.Checks) != 0 {
		t.Errorf("HIST-2's refused answer is %+v, want 500, no parse_error and no check", got)
	}
	if got := a.Issues[0].Routes[historyRouteV2]; got.Status != http.StatusOK || !strings.Contains(got.ParseError, "neither checks nor items") || len(got.Checks) != 0 {
		t.Errorf("HIST-1's v2 answer is %+v, want 200 with the body's fault as its parse_error and no check", got)
	}
	if got, _ := d.agent("HIST-2 " + historyRouteV2); !strings.HasPrefix(got, "loadgen-results-history/capture-before/") {
		t.Errorf("the before capture's read came with User-Agent %q, want loadgen-results-history/capture-before/<id>", got)
	}
}

// A capture refuses a label that is none of the three, and a fake whose counts name no last
// logged request: an older fake would bracket every read with an empty log, a clean answer the
// capture could not have seen fail.
func TestTheCaptureRefusesAnUnknownLabelAndAFakeWithoutARequestLog(t *testing.T) {
	t.Parallel()
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"started":"2026-12-01T00:00:00Z","requests":{},"dependencies":{"ci":0},"unhandled":0,"installations":{}}`)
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
	if err := runResultsHistoryCapture(args("main", old.URL)); err == nil || !strings.Contains(err.Error(), "request log") {
		t.Errorf("a fake whose counts name no last logged request gave %v, want a refusal naming the log", err)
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

// With -pg-file the capture writes, beside its answers and under its label, the distinct failed_by
// log ids of each table of unread facts the database holds with that column, and lists absent a
// table the database does not hold or holds with no failed_by column.
func TestTheCaptureWritesTheUnreadFactsFailedBy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	base := isolatedTestDatabaseURL(t, ctx, database)
	exec := func(sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	created := map[string][]string{"commit_holds_unread": {"log-1", "log-2"}, "pull_request_merge_unread": {"log-3"}}
	exec(`create schema unread_fixture`)
	for table, ids := range created {
		exec(`create table unread_fixture.` + table + ` (sha text, failed_by text)`)
		exec(`insert into unread_fixture.` + table + ` values ('x', null)`)
		for _, id := range ids {
			exec(`insert into unread_fixture.` + table + ` values ('a', '` + id + `'), ('b', '` + id + `')`)
		}
	}
	exec(`create table unread_fixture.branch_commit_reads (sha text)`)
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	pg := base + sep + "search_path=unread_fixture"
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		t.Fatal(err)
	}
	var schema string
	if err := conn.QueryRow(ctx, `select current_schema()`).Scan(&schema); err != nil || schema != "unread_fixture" {
		t.Fatalf("the fixture's connection reads schema %q (%v), want unread_fixture", schema, err)
	}
	_ = conn.Close(ctx)

	d := newCaptureDispatch(t, "", func(string, string) (int, string) { return http.StatusOK, `{"checks":[],"items":[]}` })
	dir := t.TempDir()
	plan := writeCapturePlan(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "pg-url"), []byte(pg+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runResultsHistoryCapture([]string{"-plan", plan, "-url", d.server.URL, "-token-file", filepath.Join(dir, "token"),
		"-label", "head", "-pg-file", filepath.Join(dir, "pg-url"), "-out", filepath.Join(dir, "results-history-answers-head.json")}); err != nil {
		t.Fatalf("results-history-capture: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "results-history-unread-head.json"))
	if err != nil {
		t.Fatalf("the head capture wrote no unread record under its label: %v", err)
	}
	var rec historyUnreadRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Label != "head" || len(rec.FailedBy) != len(created) {
		t.Errorf("the record is %+v, want the head's, reading the %d tables the fixture made with failed_by", rec, len(created))
	}
	for table, ids := range created {
		if got := rec.FailedBy[table]; !slices.Equal(got, ids) {
			t.Errorf("%s's failed_by is %v, want %v", table, got, ids)
		}
	}
	for _, table := range []string{"branch_commit_reads", "repository_default_branches"} {
		if !slices.Contains(rec.Absent, table) {
			t.Errorf("the record lists %v absent, which lacks %s", rec.Absent, table)
		}
	}
	for _, table := range rec.Absent {
		if _, read := rec.FailedBy[table]; read {
			t.Errorf("the record lists %s both read and absent", table)
		}
	}
}

// With -serial 1 the first read alone runs between quiet brackets of the fake's log; the others
// run with no span, and the log's rows reach the record only through the serial read.
func TestTheCaptureRunsTheFirstReadsSerially(t *testing.T) {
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
		"-label", "head", "-fake", fakeServer.URL, "-serial", "1", "-concurrency", "3", "-out", out}); err != nil {
		t.Fatalf("results-history-capture: %v", err)
	}
	a := readCapture(t, out)
	for _, r := range a.Reads {
		if serial := r.ID == 1; serial != (r.Serial != nil) {
			t.Errorf("read %d records the serial span %+v, want one on read 1 alone", r.ID, r.Serial)
		}
	}
	if a.Reads[0].Serial == nil || a.Reads[0].Serial.AfterTo != int64(len(a.Requests)) {
		t.Errorf("the capture holds %d requests of the fake's log up to %+v, want the log through the serial read's last bracket", len(a.Requests), a.Reads[0].Serial)
	}
}
