package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/verify"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

type historyGot struct {
	event, guid string
	body        map[string]any
	tip         string
	compare     int
}

func (g historyGot) lane() string {
	repo, _ := g.body["repository"].(map[string]any)
	full, _ := repo["full_name"].(string)
	if g.event == "push" {
		ref, _ := g.body["ref"].(string)
		return full + "@" + ref
	}
	if pr, ok := g.body["pull_request"].(map[string]any); ok {
		return full + "#" + fmt.Sprint(pr["number"])
	}
	if mg, ok := g.body["merge_group"].(map[string]any); ok {
		ref, _ := mg["head_ref"].(string)
		number := ref[strings.LastIndex(ref, "/pr-")+4:]
		return full + "#" + number[:strings.IndexByte(number, '-')]
	}
	return full
}

type historyListenerSpy struct {
	secret string
	fake   string
	mu     sync.Mutex
	got    []historyGot
	forged int
}

func (s *historyListenerSpy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.Header.Get("X-Hub-Signature-256") != verify.GithubSignature(s.secret, body) {
		s.mu.Lock()
		s.forged++
		s.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	got := historyGot{event: r.Header.Get("X-GitHub-Event"), guid: r.Header.Get("X-GitHub-Delivery")}
	if err := json.Unmarshal(body, &got.body); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if s.fake != "" && got.event == "push" {
		repo := got.body["repository"].(map[string]any)["full_name"].(string)
		ref := got.body["ref"].(string)
		got.tip = historyFakeTip(s.fake, repo, strings.TrimPrefix(ref, "refs/heads/"))
		if forced, _ := got.body["forced"].(bool); forced {
			resp, err := http.Get(s.fake + "/repos/" + repo + "/compare/" + got.body["before"].(string) + "..." + got.body["after"].(string))
			if err == nil {
				got.compare = resp.StatusCode
				_ = resp.Body.Close()
			}
		}
	}
	s.mu.Lock()
	s.got = append(s.got, got)
	s.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (s *historyListenerSpy) deliveries() ([]historyGot, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got), s.forged
}

func historyFakeTip(fake, repo, branch string) string {
	resp, err := http.Get(fake + "/repos/" + repo + "/git/ref/heads/" + branch)
	if err != nil {
		return "error"
	}
	defer func() { _ = resp.Body.Close() }()
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&ref) != nil {
		return "status " + strconv.Itoa(resp.StatusCode)
	}
	return ref.Object.SHA
}

type historyWrittenPost struct {
	issue string
	body  map[string]any
	at    time.Time
}

type historyDispatchSpy struct {
	mu        sync.Mutex
	documents map[string]string
	results   []historyWrittenPost
	agents    []string
	refuse    func(issue string, body map[string]any) (status int, code, retryAfter string)
	onRead    func(r *http.Request)
}

func newHistoryDispatchSpy(t *testing.T) (*historyDispatchSpy, *httptest.Server) {
	t.Helper()
	spy := &historyDispatchSpy{documents: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/issues/{key}/artifacts", func(w http.ResponseWriter, r *http.Request) {
		var upload struct{ Name, Content string }
		if err := json.NewDecoder(r.Body).Decode(&upload); err != nil || upload.Name != "verification.md" || r.Header.Get("Authorization") != "Bearer dispatch-token" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		spy.mu.Lock()
		spy.documents[r.PathValue("key")] = upload.Content
		spy.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	})
	mux.HandleFunc("POST /api/v1/issues/{key}/results", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		spy.mu.Lock()
		spy.results = append(spy.results, historyWrittenPost{issue: r.PathValue("key"), body: body, at: time.Now()})
		status, code, retryAfter := 0, "", ""
		if spy.refuse != nil {
			status, code, retryAfter = spy.refuse(r.PathValue("key"), body)
		}
		spy.mu.Unlock()
		if status != 0 {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"code":%q,"message":"refused"}`, code)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"line":"recorded"}`))
	})
	read := func(answer string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			spy.mu.Lock()
			spy.agents = append(spy.agents, r.Header.Get("User-Agent"))
			onRead := spy.onRead
			spy.mu.Unlock()
			if onRead != nil {
				onRead(r)
			}
			_, _ = w.Write([]byte(answer))
		}
	}
	mux.HandleFunc("GET /api/v1/issues/{key}/results", read(`{"checks":[],"issue":"x","verification_artifact_id":""}`))
	mux.HandleFunc("GET /api/v2/issues/{key}/checks", read(`{"items":[],"total":0,"limit":100,"issue":"x","verification_artifact_id":""}`))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return spy, srv
}

func (s *historyDispatchSpy) taken() (map[string]string, []historyWrittenPost, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	documents := make(map[string]string, len(s.documents))
	for key, content := range s.documents {
		documents[key] = content
	}
	return documents, slices.Clone(s.results), slices.Clone(s.agents)
}

func historyFakeServer(t *testing.T, sample *githubfake.Sample) string {
	t.Helper()
	fake, err := githubfake.New(githubfake.Options{Repositories: historyFixtureRepos, Latency: githubfake.LatencyNone, Sample: sample})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	return srv.URL
}

func instantSleep(ctx context.Context, _ time.Time) bool { return ctx.Err() == nil }

// The feed tells the fake the plan's history, so the fake answers each branch at the history's
// tip, arms each watch, writes each chosen issue's Verification document with the CI check where a
// head of it runs CI, and posts, signed, each whole head's CI as the fake answers it at the time it
// made it, and each fed event, every branch's pushes and every pull request's events in the plan's
// order.
func TestTheFeedTellsTheFakeTheHistoryAndPostsEachLaneInOrder(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlanHistory(t, historyFixtureHeads(80), 1, 30, 40)
	fake := historyFakeServer(t, sample)
	listener := &historyListenerSpy{secret: "secret"}
	listenerSrv := httptest.NewServer(listener)
	t.Cleanup(listenerSrv.Close)
	dispatch, dispatchSrv := newHistoryDispatchSpy(t)
	f := &historyFeed{plan: plan, idx: newHistoryIndex(plan.History), fake: newHistoryFakeClient(fake), dispatch: newHistoryDispatch(dispatchSrv.URL, "dispatch-token"),
		poster: webhookPoster{client: listenerSrv.Client(), listener: listenerSrv.URL, secret: "secret"},
		rate:   1e6, inflight: 8, sample: sample, now: time.Now, sleep: instantSleep, lg: log.New(io.Discard, "", 0)}
	rec, err := f.prewindow(context.Background(), 0)
	if err != nil {
		t.Fatalf("feed: %v", err)
	}
	if rec.HistoryTold != len(plan.History.Repositories) || rec.WatchesArmed != len(plan.Watches) || rec.CIMadeAt.IsZero() {
		t.Errorf("the feed told %d repositories, armed %d watches, read the CI made at %s; want %d, %d and a time",
			rec.HistoryTold, rec.WatchesArmed, rec.CIMadeAt, len(plan.History.Repositories), len(plan.Watches))
	}
	for _, r := range plan.History.Repositories {
		for branch, tip := range r.Branches {
			if got := historyFakeTip(fake, r.Repository, branch); got != tip {
				t.Errorf("the fake answers %s's %s at %s; want the history's tip %s", r.Repository, branch, got, tip)
			}
		}
	}
	documents, _, _ := dispatch.taken()
	written := 0
	for _, issue := range plan.Issues {
		content, ok := documents[issue.Key]
		if ok != issue.Document {
			t.Errorf("the feed wrote the Verification document of %s %t; the plan writes one there %t", issue.Key, ok, issue.Document)
		}
		if !ok {
			continue
		}
		written++
		if strings.Contains(content, "#"+plan.Checks.CI+" ") != issue.CI || !strings.Contains(content, "#"+plan.Checks.AfterMerge+" ") {
			t.Errorf("the Verification document of %s (CI %t) is %q; want the after_merge check, and the CI check where a head runs CI", issue.Key, issue.CI, content)
		}
	}
	if written == 0 || written != rec.Verifications.Sent {
		t.Errorf("the feed wrote %d documents and records %d; want the plan's documents, each recorded", written, rec.Verifications.Sent)
	}
	got, forged := listener.deliveries()
	if forged != 0 {
		t.Errorf("the listener refused %d deliveries' signatures", forged)
	}
	ci := map[string]map[string]int{}
	byLane := map[string][]string{}
	for _, d := range got {
		switch d.event {
		case "check_run", "check_suite", "workflow_run":
			object := d.body[d.event].(map[string]any)
			sha, _ := object["head_sha"].(string)
			if ci[sha] == nil {
				ci[sha] = map[string]int{}
			}
			ci[sha][d.event]++
			if started, ok := object["started_at"].(string); ok && started != rec.CIMadeAt.UTC().Format(time.RFC3339) {
				t.Errorf("a check run of %s started at %s; want the fake's made time %s", sha, started, rec.CIMadeAt)
			}
		default:
			byLane[d.lane()] = append(byLane[d.lane()], historyGotStep(d))
		}
	}
	for _, head := range plan.Prewindow.CIHeads {
		runs := sample.CheckRunCount(head.SHA)
		if want := map[string]int{"check_run": runs, "check_suite": 1, "workflow_run": 1}; runs > 0 && fmt.Sprint(ci[head.SHA]) != fmt.Sprint(want) {
			t.Errorf("the listener got %v of %s#%d's CI; want %v", ci[head.SHA], head.Repo, head.Number, want)
		}
	}
	planned := map[string][]string{}
	for _, e := range plan.Prewindow.Events {
		planned[e.lane()] = append(planned[e.lane()], historyEventStep(e))
	}
	for lane, steps := range planned {
		if !slices.Equal(byLane[lane], steps) {
			t.Errorf("the listener got %s's deliveries %v; want the plan's %v in order", lane, byLane[lane], steps)
		}
	}
	sent := 0
	for _, s := range rec.Deliveries {
		sent += s.Sent
	}
	if sent != len(got) {
		t.Errorf("the record counts %d deliveries; the listener got %d", sent, len(got))
	}
}

func historyGotStep(d historyGot) string {
	if d.event == "push" {
		return "push " + d.body["after"].(string)
	}
	return d.event + " " + fmt.Sprint(d.body["action"])
}

func historyEventStep(e historyEvent) string {
	if e.Kind == "push" {
		return "push " + e.After
	}
	return e.Kind + " " + e.Action
}

// loadgen results-history-feed -results writes the plan's results before the window into the
// record the first invocation wrote, keeping what it holds: a write Dispatch refuses for a failed
// GitHub read is written again after the Retry-After it names, and each try is recorded with its
// status, code and Retry-After. A before_merge result states its negative control.
func TestTheFeedsResultsRetryARefusalAfterItsRetryAfter(t *testing.T) {
	t.Parallel()
	plan := mustPlanHistory(t, historyFixtureHeads(120), 1, 40, 60)
	dir := t.TempDir()
	planPath, tokenPath, out := filepath.Join(dir, resultsHistoryPlanFile), filepath.Join(dir, "token"), filepath.Join(dir, resultsHistoryFeedFile)
	if err := writeIndentedJSON(planPath, plan); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenPath, []byte("dispatch-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeIndentedJSON(out, historyFeedRecord{Schema: resultsHistorySchema, HistoryTold: 2, WatchesArmed: 7}); err != nil {
		t.Fatal(err)
	}
	dispatch, dispatchSrv := newHistoryDispatchSpy(t)
	first := plan.Prewindow.Results[0]
	refused := 0
	dispatch.refuse = func(issue string, body map[string]any) (int, string, string) {
		if issue == first.Issue && body["commit"] == first.Commit && refused == 0 {
			refused++
			return http.StatusBadGateway, "GITHUB_UNREADABLE", "1"
		}
		return 0, "", ""
	}
	started := time.Now()
	if err := runResultsHistoryFeed([]string{"-results", "-plan", planPath, "-url", dispatchSrv.URL, "-token-file", tokenPath, "-out", out}); err != nil {
		t.Fatalf("results-history-feed -results: %v", err)
	}
	rec, held, err := readHistoryFeedRecord(out)
	if err != nil || !held {
		t.Fatalf("read the record: %v (held %t)", err, held)
	}
	if rec.HistoryTold != 2 || rec.WatchesArmed != 7 || len(rec.Results) != len(plan.Prewindow.Results) {
		t.Fatalf("the record holds %d told, %d watches and %d results; want the first invocation's 2 and 7 and the plan's %d results",
			rec.HistoryTold, rec.WatchesArmed, len(rec.Results), len(plan.Prewindow.Results))
	}
	tries := rec.Results[0].Tries
	if len(tries) != 2 || tries[0].Status != http.StatusBadGateway || tries[0].Code != "GITHUB_UNREADABLE" || tries[0].RetryAfter != "1" ||
		tries[1].Status != http.StatusCreated || tries[1].At.Sub(tries[0].At) < time.Second || tries[0].At.Before(started.Add(-time.Second)) || !rec.Results[0].Recorded {
		t.Errorf("the refused write is %+v; want 502 GITHUB_UNREADABLE naming Retry-After 1, then 201 a second later, recorded", rec.Results[0])
	}
	for i, w := range rec.Results[1:] {
		if len(w.Tries) != 1 || w.Tries[0].Status != http.StatusCreated || !w.Recorded {
			t.Errorf("result %d is %+v; want one 201, recorded", i+1, w)
		}
	}
	_, written, _ := dispatch.taken()
	for _, written := range written {
		var planned *historyResult
		for i, r := range plan.Prewindow.Results {
			if r.Issue == written.issue && r.Commit == written.body["commit"] {
				planned = &plan.Prewindow.Results[i]
			}
		}
		if planned == nil || written.body["check"] != planned.Check || written.body["verdict"] != planned.Verdict ||
			(planned.Check == plan.Checks.BeforeMerge) != (written.body["negative_control"] != nil) {
			t.Errorf("Dispatch got the result %v on %s; want a planned result, with a negative control for a before_merge one", written.body, written.issue)
		}
	}
}

// The feed's record keeps the key of the issue the harness wrote for the run, which the window,
// the capture and the judge read from there; where the plan holds none, it keeps why, so the
// judge can fail the withheld line naming it.
func TestTheFeedRecordKeepsTheWrittenIssuesKeyOrWhyItHoldsNone(t *testing.T) {
	t.Parallel()
	seeded := historyFixtureSeeded(300)
	written := historyFixtureWritten(seeded)
	for _, held := range []bool{true, false} {
		record := written
		if !held {
			record = historyWrittenRecord{Schema: resultsHistorySchema, Error: "the copy already names the written head"}
		}
		plan := mustPlanWritten(t, seeded, record, 1, 40, 10)
		f := &historyFeed{plan: plan, lg: log.New(io.Discard, "", 0)}
		keys, why := f.written()
		switch {
		case held && (!slices.Equal(keys, []string{written.Key}) || why != ""):
			t.Errorf("the feed records the written issues %v (%q); want %s alone", keys, why, written.Key)
		case !held && (len(keys) != 0 || why == ""):
			t.Errorf("the feed records the written issues %v (%q); want none, and why", keys, why)
		}
	}
}
