package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// The window runs each step in the plan's order against the fake: it arms a step's rule and tells
// the fake its move before it posts the step's events, so the forced push reaches the listener with
// the fake already at its tip and refusing the comparison that names it once; the late pushes
// reach it L2's first, with the fake at L2; the refused write is refused by the fake's rule on its
// pair read, recorded with Dispatch's status, code and Retry-After, and written again after it.
// Each read names its class and id in its User-Agent, the stale reads stop once three in a row are
// known, each told move gets the time Dispatch stored its tip, and the record keeps the fake's rule
// counts and its moves in the order the plan made them.
func TestTheWindowArmsEachRuleBeforeItsMoveAndPostsEachStepInOrder(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlanSeeded(t, historyFixtureSeeded(1500), 1, 60, 0)
	fake := historyFakeServer(t, sample)
	if err := newHistoryFakeClient(fake).post(context.Background(), githubfake.HistoryPath, plan.History); err != nil {
		t.Fatalf("tell the fake the history: %v", err)
	}
	listener := &historyListenerSpy{secret: "secret", fake: fake}
	listenerSrv := httptest.NewServer(listener)
	t.Cleanup(listenerSrv.Close)
	dispatch, dispatchSrv := newHistoryDispatchSpy(t)
	var refusedWrite *historyResult
	for _, s := range plan.Window {
		if s.Result != nil && s.Result.Refuse != nil {
			refusedWrite = s.Result
		}
	}
	if refusedWrite == nil {
		t.Fatal("the plan holds no refused write")
	}
	merge := refusedWrite.Refuse.Names[1]
	dispatch.refuse = func(issue string, body map[string]any) (int, string, string) {
		if issue != refusedWrite.Issue || body["commit"] != refusedWrite.Commit {
			return 0, "", ""
		}
		resp, err := http.Get(fake + "/repos/" + refusedWrite.Repo + "/compare/" + refusedWrite.Commit + "..." + merge)
		if err != nil {
			return http.StatusInternalServerError, "INTERNAL", ""
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return http.StatusBadGateway, "GITHUB_UNREADABLE", "1"
		}
		return 0, "", ""
	}
	var polls sync.Map
	w := &historyWindow{plan: plan, idx: newHistoryIndex(plan.History), fake: newHistoryFakeClient(fake), dispatch: newHistoryDispatch(dispatchSrv.URL, "dispatch-token"),
		poster: webhookPoster{client: listenerSrv.Client(), listener: listenerSrv.URL, secret: "secret"},
		tips: func(_ context.Context, repo, branch string) (string, error) {
			n, _ := polls.LoadOrStore(repo+"@"+branch, new(atomic.Int64))
			if n.(*atomic.Int64).Add(1) < 2 {
				return "", nil
			}
			return historyFakeTip(fake, repo, branch), nil
		},
		states: func(_ context.Context, repo, branch, sha string) *historyStaleState {
			tip := historyFakeTip(fake, repo, branch)
			on := false
			return &historyStaleState{At: time.Now(), Tip: tip, Row: true, OnBranch: &on, ComparedTip: tip}
		},
		duration: 3 * time.Second, completeRate: 20, staleEvery: 20 * time.Millisecond, movedEvery: 50 * time.Millisecond, withheldEvery: 100 * time.Millisecond,
		storedEvery: 10 * time.Millisecond, storedLongest: time.Second, lateWatch: 200 * time.Millisecond, now: time.Now, sleep: sleepUntil, lg: log.New(io.Discard, "", 0)}
	rec := w.run(context.Background(), time.Now())

	var kinds, wantKinds []string
	for _, s := range plan.Window {
		wantKinds = append(wantKinds, s.Kind)
	}
	for _, s := range rec.Steps {
		kinds = append(kinds, s.Kind)
		if s.Error != "" {
			t.Errorf("step %s at %s: %s", s.Kind, s.Planned, s.Error)
		}
		if s.Tip != "" && (!s.Told || s.StoredAt.IsZero() || (len(s.Deliveries) > 0 && s.PushedAt.IsZero())) {
			t.Errorf("the %s move to %s: told %t, pushed at %s, stored at %s; want each", s.Kind, s.Tip, s.Told, s.PushedAt, s.StoredAt)
		}
	}
	if !slices.Equal(kinds, wantKinds) {
		t.Errorf("the window ran the steps %v; want the plan's %v", kinds, wantKinds)
	}
	var forced, late []historyGot
	got, _ := listener.deliveries()
	for _, d := range got {
		if d.event != "push" {
			continue
		}
		if f, _ := d.body["forced"].(bool); f {
			forced = append(forced, d)
		}
		after := d.body["after"].(string)
		for _, s := range plan.Window {
			if s.Kind == historyStepLatePush && s.Move.Tip == after {
				late = append(late, d)
			}
		}
		if d.tip == "" || (d.tip != after && !slices.ContainsFunc(late, func(l historyGot) bool { return l.body["after"] == after })) {
			t.Errorf("the push to %s arrived with the fake's branch at %q; want the step's move told first", after, d.tip)
		}
	}
	var lateTips []string
	for _, s := range plan.Window {
		if s.Kind == historyStepLatePush {
			lateTips = append(lateTips, s.Move.Tip)
		}
	}
	if len(forced) != 1 || forced[0].compare != http.StatusBadGateway || forced[0].tip != forced[0].body["after"] {
		t.Errorf("the forced pushes %+v; want one, arriving with the fake at its tip and refusing its comparison once (502)", forced)
	}
	if len(late) != 2 || late[0].body["after"] != lateTips[1] || late[1].body["after"] != lateTips[0] || late[0].tip != lateTips[1] || late[1].tip != lateTips[1] {
		t.Errorf("the late pushes arrived as %+v; want L2's (%s) then L1's (%s), the fake at L2 for both", late, lateTips[1], lateTips[0])
	}
	var refused *historyWrite
	for i := range rec.Results {
		if rec.Results[i].Result.Kind == historyResultRefusedWrite {
			refused = &rec.Results[i]
		}
	}
	if refused == nil || len(refused.Tries) < 2 || len(refused.Tries) > historyResultTries || refused.Tries[0].Status != http.StatusBadGateway ||
		refused.Tries[0].Code != "GITHUB_UNREADABLE" || refused.Tries[0].RetryAfter != "1" || refused.Tries[len(refused.Tries)-1].Status != http.StatusCreated ||
		refused.Tries[1].At.Sub(refused.Tries[0].At) < time.Second {
		t.Errorf("the refused write is %+v; want 502 GITHUB_UNREADABLE with Retry-After 1, then 201 at least a second later", refused)
	}
	classes := map[string]int{}
	stale := map[string]int{}
	_, _, agents := dispatch.taken()
	for _, agent := range agents {
		class, _, ok := strings.Cut(strings.TrimPrefix(agent, historyUserAgentPrefix), "/")
		if !strings.HasPrefix(agent, historyUserAgentPrefix) || !ok {
			t.Errorf("a read named the User-Agent %q; want %s<class>/<id>", agent, historyUserAgentPrefix)
		}
		classes[class]++
	}
	present := map[string]int{}
	for _, r := range rec.Reads {
		if r.Class == historyReadStale {
			stale[r.Issue]++
			if r.StateBefore == nil || r.StateAfter == nil {
				t.Errorf("stale read %d of %s records the state before %+v and after %+v; want the stored state on each side of it", r.ID, r.Issue, r.StateBefore, r.StateAfter)
			}
			if historyStablePresent(r) {
				present[r.Issue+" "+r.Route]++
			}
		}
		if r.Status != http.StatusOK || r.Answer == nil || r.NotKnown != 0 {
			t.Errorf("read %d of %s (%s, %s) answered %d with %d not known; want 200 with its answer projected", r.ID, r.Issue, r.Class, r.Route, r.Status, r.NotKnown)
		}
	}
	for issue := range stale {
		for _, route := range []string{historyRouteV1, historyRouteV2} {
			if present[issue+" "+route] > 1 {
				t.Errorf("the %s reads of the stale issue %s found its answer stored at the stored tip %d times; want the reads to stop at the first",
					route, issue, present[issue+" "+route])
			}
		}
	}
	if len(stale) == 0 || classes[historyReadComplete] == 0 || classes[historyReadMoved] == 0 || classes[historyReadWithheld] == 0 {
		t.Errorf("the reads by class are %v with stale reads %v; want each class", classes, stale)
	}
	if rec.Rules[historyForcedRule].Refused != 1 || rec.Rules[historyRefusedRule].Refused != 1 {
		t.Errorf("the fake's rules counted %v; want the forced push's and the refused write's each refusing once", rec.Rules)
	}
	var tips []string
	for _, m := range rec.Moves {
		tips = append(tips, m.Tip)
	}
	var wantTips []string
	for _, s := range plan.Window {
		if s.Move != nil {
			wantTips = append(wantTips, s.Move.Tip)
		}
	}
	if !slices.Equal(tips, wantTips) {
		t.Errorf("the fake took the moves %v; want the plan's %v in order", tips, wantTips)
	}
}

// The window records the late redelivery: the push a later push to its branch overtook, when the
// listener answered it, and the branch's stored tip read after that answer, so the late-push
// control can read whether the tip still names the push that overtook it. It also keeps the fake's
// log of the window's comparisons and a reading of each clock at the start and at the end.
func TestTheWindowRecordsTheLateRedeliveryAndTheCensusInputs(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlanSeeded(t, historyFixtureSeeded(600), 1, 40, 40)
	fake := historyFakeServer(t, sample)
	client := newHistoryFakeClient(fake)
	ctx := context.Background()
	if err := client.post(ctx, githubfake.HistoryPath, plan.History); err != nil {
		t.Fatalf("tell the fake the history: %v", err)
	}
	listener := &historyListenerSpy{secret: "secret"}
	listenerSrv := httptest.NewServer(listener)
	t.Cleanup(listenerSrv.Close)
	_, dispatchSrv := newHistoryDispatchSpy(t)
	w := &historyWindow{plan: plan, idx: newHistoryIndex(plan.History), fake: client, dispatch: newHistoryDispatch(dispatchSrv.URL, "dispatch-token"),
		poster: webhookPoster{client: listenerSrv.Client(), listener: listenerSrv.URL, secret: "secret"},
		tips: func(_ context.Context, repo, branch string) (string, error) {
			return historyFakeTip(fake, repo, branch), nil
		},
		duration: 2 * time.Second, completeRate: 0, staleEvery: time.Hour, movedEvery: time.Hour, withheldEvery: time.Hour,
		storedEvery: 20 * time.Millisecond, storedLongest: time.Second, lateWatch: 300 * time.Millisecond, now: time.Now, sleep: sleepUntil,
		lg: log.New(io.Discard, "", 0)}
	rec := w.run(ctx, time.Now())

	var late []string
	for _, s := range plan.Window {
		if s.Kind == historyStepLatePush {
			late = append(late, s.Move.Tip)
		}
	}
	if rec.LatePush == nil {
		t.Fatalf("the window recorded no late redelivery; the plan holds the late pushes %v", late)
	}
	if rec.LatePush.After != late[0] || rec.LatePush.Branch != historyDefaultBranch || rec.LatePush.DeliveredAt.IsZero() || len(rec.LatePush.Tips) == 0 {
		t.Errorf("the late redelivery is %+v; want the overtaken push to %s on %s, when the listener answered it, and the stored tip read after it",
			rec.LatePush, late[0], historyDefaultBranch)
	}
	for _, reading := range rec.LatePush.Tips {
		if reading.At.Before(rec.LatePush.DeliveredAt) || (reading.Error == "" && reading.Tip != late[1]) {
			t.Errorf("a tip read for the late redelivery is %+v; want it after the delivery at %s, naming the push that overtook it (%s)",
				reading, rec.LatePush.DeliveredAt, late[1])
		}
	}
	if rec.Requests == nil || rec.RequestsUnread != "" || rec.RequestsSeq < rec.RequestsFrom {
		t.Errorf("the window read the fake's log from %d to %d into %v and says %q; want its rows, no reason and a span that does not run backwards",
			rec.RequestsFrom, rec.RequestsSeq, rec.Requests, rec.RequestsUnread)
	}
	for _, r := range rec.Requests {
		if r.Class != historyCompareClass {
			t.Errorf("the window kept the request %+v of the fake's log; want its comparisons alone", r)
		}
	}
	sources := map[string]int{}
	for _, s := range rec.Skew {
		sources[s.Source]++
		if s.Sent.IsZero() || s.Answered.Before(s.Sent) {
			t.Errorf("the skew reading %+v names no request and answer of the runner's clock", s)
		}
	}
	if sources["fake"] != 2 || sources["dispatch"] != 2 {
		t.Errorf("the window read the clocks %v; want the fake's and Dispatch's at the start and the end", sources)
	}
}

// A request log the window cannot read whole leaves the record's requests unset and says why, so
// the census reads it as missing evidence rather than as a log holding the rows of one page.
func TestAnUnreadRequestLogLeavesTheRecordsRequestsUnset(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlanSeeded(t, historyFixtureSeeded(300), 1, 20, 10)
	fake := historyFakeServer(t, sample)
	var pages atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, githubfake.RequestsPath) && pages.Add(1) > 1 {
			http.Error(w, "the log page timed out", http.StatusGatewayTimeout)
			return
		}
		answer, err := http.Get(fake + r.URL.RequestURI())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = answer.Body.Close() }()
		w.WriteHeader(answer.StatusCode)
		_, _ = io.Copy(w, answer.Body)
	}))
	t.Cleanup(proxy.Close)
	ctx := context.Background()
	if err := newHistoryFakeClient(fake).post(ctx, githubfake.HistoryPath, plan.History); err != nil {
		t.Fatalf("tell the fake the history: %v", err)
	}
	listener := &historyListenerSpy{secret: "secret"}
	listenerSrv := httptest.NewServer(listener)
	t.Cleanup(listenerSrv.Close)
	_, dispatchSrv := newHistoryDispatchSpy(t)
	w := &historyWindow{plan: plan, idx: newHistoryIndex(plan.History), fake: newHistoryFakeClient(proxy.URL), dispatch: newHistoryDispatch(dispatchSrv.URL, "dispatch-token"),
		poster:   webhookPoster{client: listenerSrv.Client(), listener: listenerSrv.URL, secret: "secret"},
		duration: 300 * time.Millisecond, completeRate: 0, staleEvery: time.Hour, movedEvery: time.Hour, withheldEvery: time.Hour,
		storedEvery: time.Hour, storedLongest: time.Hour, lateWatch: time.Hour, now: time.Now, sleep: sleepUntil, lg: log.New(io.Discard, "", 0)}
	rec := w.run(ctx, time.Now())
	if rec.Requests != nil || rec.RequestsUnread == "" {
		t.Errorf("the record holds %d requests and says %q; want no rows at all and the reason the log could not be read whole", len(rec.Requests), rec.RequestsUnread)
	}
	if read := pages.Load(); read < 2 {
		t.Errorf("the window read the request log %d times; want the read before the window and the read of its comparisons", read)
	}
	if rec.RequestsSeq != 0 {
		t.Errorf("the record says the log was read as far as %d; want 0, since no page of the window's comparisons came back whole", rec.RequestsSeq)
	}
}

// The fake's log holds every comparison and only the newest of every other class, and says how
// many it dropped; the window record keeps that count, so a log short because the fake dropped
// rows is as plain to the judge as one it could not read.
func TestTheWindowRecordsTheRequestsTheFakeDropped(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlanSeeded(t, historyFixtureSeeded(300), 1, 20, 10)
	fake := historyFakeServer(t, sample)
	const dropped = 7
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, err := http.Get(fake + r.URL.RequestURI())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = answer.Body.Close() }()
		body, err := io.ReadAll(answer.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if strings.HasPrefix(r.URL.Path, githubfake.RequestsPath) && answer.StatusCode == http.StatusOK {
			var told githubfake.RequestsAnswer
			if err := json.Unmarshal(body, &told); err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			told.Dropped = dropped
			if body, err = json.Marshal(told); err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
		}
		w.WriteHeader(answer.StatusCode)
		_, _ = w.Write(body)
	}))
	t.Cleanup(proxy.Close)
	ctx := context.Background()
	if err := newHistoryFakeClient(fake).post(ctx, githubfake.HistoryPath, plan.History); err != nil {
		t.Fatalf("tell the fake the history: %v", err)
	}
	listener := &historyListenerSpy{secret: "secret"}
	listenerSrv := httptest.NewServer(listener)
	t.Cleanup(listenerSrv.Close)
	_, dispatchSrv := newHistoryDispatchSpy(t)
	w := &historyWindow{plan: plan, idx: newHistoryIndex(plan.History), fake: newHistoryFakeClient(proxy.URL), dispatch: newHistoryDispatch(dispatchSrv.URL, "dispatch-token"),
		poster:   webhookPoster{client: listenerSrv.Client(), listener: listenerSrv.URL, secret: "secret"},
		duration: 300 * time.Millisecond, completeRate: 0, staleEvery: time.Hour, movedEvery: time.Hour, withheldEvery: time.Hour,
		storedEvery: time.Hour, storedLongest: time.Hour, lateWatch: time.Hour, now: time.Now, sleep: sleepUntil, lg: log.New(io.Discard, "", 0)}
	rec := w.run(ctx, time.Now())
	if rec.RequestsDropped != dropped || rec.RequestsUnread != "" || rec.Requests == nil {
		t.Errorf("the record says %d requests dropped, %q unread and holds %v; want the fake's %d dropped, no reason and its rows",
			rec.RequestsDropped, rec.RequestsUnread, rec.Requests, dropped)
	}
}

// The read that takes the log's end before the window opens is the watermark every later read is
// measured from, so its failure leaves the whole log unread: the record says so and holds no rows,
// and the read at the end of the window does not overwrite the reason with an empty slice, which
// would pass the census on a log nobody could place.
func TestAFailedWatermarkLeavesTheWholeRequestLogUnread(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlanSeeded(t, historyFixtureSeeded(300), 1, 20, 10)
	fake := historyFakeServer(t, sample)
	var pages atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, githubfake.RequestsPath) && pages.Add(1) == 1 {
			http.Error(w, "the log is not serving yet", http.StatusServiceUnavailable)
			return
		}
		answer, err := http.Get(fake + r.URL.RequestURI())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = answer.Body.Close() }()
		w.WriteHeader(answer.StatusCode)
		_, _ = io.Copy(w, answer.Body)
	}))
	t.Cleanup(proxy.Close)
	ctx := context.Background()
	if err := newHistoryFakeClient(fake).post(ctx, githubfake.HistoryPath, plan.History); err != nil {
		t.Fatalf("tell the fake the history: %v", err)
	}
	listener := &historyListenerSpy{secret: "secret"}
	listenerSrv := httptest.NewServer(listener)
	t.Cleanup(listenerSrv.Close)
	_, dispatchSrv := newHistoryDispatchSpy(t)
	w := &historyWindow{plan: plan, idx: newHistoryIndex(plan.History), fake: newHistoryFakeClient(proxy.URL), dispatch: newHistoryDispatch(dispatchSrv.URL, "dispatch-token"),
		poster:   webhookPoster{client: listenerSrv.Client(), listener: listenerSrv.URL, secret: "secret"},
		duration: 300 * time.Millisecond, completeRate: 0, staleEvery: time.Hour, movedEvery: time.Hour, withheldEvery: time.Hour,
		storedEvery: time.Hour, storedLongest: time.Hour, lateWatch: time.Hour, now: time.Now, sleep: sleepUntil, lg: log.New(io.Discard, "", 0)}
	rec := w.run(ctx, time.Now())
	if rec.Requests != nil || !strings.Contains(rec.RequestsUnread, "before the window") {
		t.Errorf("the record holds %v and says %q; want no rows and the reason naming the read before the window", rec.Requests, rec.RequestsUnread)
	}
	if read := pages.Load(); read < 2 {
		t.Errorf("the fake's log was read %d times; want the later reads to go through, so the record's emptiness is the watermark's failure and not a log nobody read", read)
	}
}
