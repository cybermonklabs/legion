package main

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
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
		duration: 3 * time.Second, completeRate: 20, staleEvery: 20 * time.Millisecond, movedEvery: 50 * time.Millisecond, withheldEvery: 100 * time.Millisecond,
		storedEvery: 10 * time.Millisecond, storedLongest: time.Second, now: time.Now, sleep: sleepUntil, lg: log.New(io.Discard, "", 0)}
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
	for _, r := range rec.Reads {
		if r.Class == historyReadStale {
			stale[r.Issue]++
		}
		if r.Status != http.StatusOK || r.Answer == nil || r.NotKnown != 0 {
			t.Errorf("read %d of %s (%s, %s) answered %d with %d not known; want 200 with its answer projected", r.ID, r.Issue, r.Class, r.Route, r.Status, r.NotKnown)
		}
	}
	for _, issue := range plan.Issues {
		if issue.Stale && stale[issue.Key] != 2*3 {
			t.Errorf("the stale issue %s was read %d times; want both routes until its answer was known for 3 reads in a row", issue.Key, stale[issue.Key])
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

// Each withheld read records, by rule id, how many requests each watch on its issue's left-out
// heads matched while it was in flight, read from the fake's counts around it: a fact the read made
// Dispatch fetch counts on that read alone, a request to the fake before the read counts on none,
// and every other read of a withheld issue records each of its watches at 0.
func TestEachWithheldReadRecordsTheWatchesItsIssueMatchedInFlight(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlanSeeded(t, historyFixtureSeeded(600), 1, 40, 0)
	fake := historyFakeServer(t, sample)
	client := newHistoryFakeClient(fake)
	ctx := context.Background()
	if err := client.post(ctx, githubfake.HistoryPath, plan.History); err != nil {
		t.Fatalf("tell the fake the history: %v", err)
	}
	for _, rule := range plan.Watches {
		if err := client.post(ctx, githubfake.RulesPath, rule); err != nil {
			t.Fatalf("arm %s: %v", rule.ID, err)
		}
	}
	shaOf := map[string]string{}
	for _, h := range plan.Heads {
		shaOf[h.Repo+"#"+strconv.Itoa(h.Number)] = h.SHA
	}
	want := map[string][]string{}
	var target historyIssue
	for _, issue := range plan.Issues {
		if !issue.Withheld {
			continue
		}
		if target.Key == "" {
			target = issue
		}
		for _, rule := range plan.Watches {
			for _, number := range issue.Pulls {
				if rule.Repository == issue.Repo && (slices.Contains(rule.Names, shaOf[issue.Repo+"#"+strconv.Itoa(number)]) ||
					(rule.Class == historyPullClass && slices.Equal(rule.Names, []string{strconv.Itoa(number)}))) {
					want[issue.Key] = append(want[issue.Key], rule.ID)
				}
			}
		}
	}
	if target.Key == "" {
		t.Fatal("the plan reads no left-out issue withheld")
	}
	pull := "/repos/" + target.Repo + "/pulls/" + strconv.Itoa(target.Pulls[0])
	var pullRule string
	for _, rule := range plan.Watches {
		if rule.Class == historyPullClass && rule.Repository == target.Repo && slices.Equal(rule.Names, []string{strconv.Itoa(target.Pulls[0])}) {
			pullRule = rule.ID
		}
	}
	if resp, err := http.Get(fake + pull); err == nil {
		_ = resp.Body.Close()
	}
	dispatch, dispatchSrv := newHistoryDispatchSpy(t)
	dispatch.onRead = func(r *http.Request) {
		if r.URL.Path == historyRoutePath(historyRouteV1, target.Key) {
			if resp, err := http.Get(fake + pull); err == nil {
				_ = resp.Body.Close()
			}
		}
	}
	quiet := plan
	quiet.Window = nil
	w := &historyWindow{plan: quiet, idx: newHistoryIndex(plan.History), fake: client, dispatch: newHistoryDispatch(dispatchSrv.URL, "dispatch-token"),
		duration: 300 * time.Millisecond, staleEvery: time.Second, movedEvery: time.Second, withheldEvery: time.Hour,
		storedEvery: time.Second, storedLongest: time.Second, now: time.Now, sleep: sleepUntil, lg: log.New(io.Discard, "", 0)}
	rec := w.run(ctx, time.Now())
	read := 0
	for _, r := range rec.Reads {
		if r.Class != historyReadWithheld {
			t.Errorf("read %d is of the class %s; want only withheld reads", r.ID, r.Class)
			continue
		}
		read++
		var ids []string
		for id, n := range r.Rules {
			ids = append(ids, id)
			wanted := 0
			if r.Issue == target.Key && r.Route == historyRouteV1 && id == pullRule {
				wanted = 1
			}
			if n != wanted {
				t.Errorf("the %s withheld read of %s records %s matching %d; want %d", r.Route, r.Issue, id, n, wanted)
			}
		}
		slices.Sort(ids)
		wantIDs := slices.Sorted(slices.Values(want[r.Issue]))
		if !slices.Equal(ids, wantIDs) {
			t.Errorf("the %s withheld read of %s records the rules %v; want its left-out heads' watches %v", r.Route, r.Issue, ids, wantIDs)
		}
	}
	if read != 2*len(want) || pullRule == "" {
		t.Errorf("the window made %d withheld reads of %d issues (pull rule %q); want each issue on both routes once", read, len(want), pullRule)
	}
}
