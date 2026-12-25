package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// The forced push's rule refuses once the comparison the intake makes of that push, its old tip
// against its new tip, and no other comparison: it names both tips and matches only where both
// are named, so a later comparison naming either tip alone, the late push's included, is not one
// of its retries.
func TestTheForcedPushsRuleRefusesTheIntakesOwnComparisonOnce(t *testing.T) {
	t.Parallel()
	plan := mustPlanHistory(t, historyFixtureHeads(600), 1, 120, 400)
	var before string
	var forced *historyStep
	for i := range plan.Window {
		s := &plan.Window[i]
		if s.Move == nil || s.Move.Branch != historyDefaultBranch || s.Kind == historyStepBasePush {
			continue
		}
		if s.Kind == historyStepForced {
			forced = s
			break
		}
		before = s.Move.Tip
	}
	if forced == nil || forced.Rule == nil || len(forced.Events) == 0 {
		t.Fatalf("the window holds no forced push with a rule and a push: %+v", forced)
	}
	want := slices.Sorted(slices.Values([]string{before, forced.Move.Tip}))
	if forced.Rule.Match != githubfake.RuleMatchAll || !slices.Equal(slices.Sorted(slices.Values(forced.Rule.Names)), want) ||
		forced.Events[0].Before != before || forced.Rule.Times != 1 {
		t.Errorf("the forced push from %s to %s arms %+v; want a rule that refuses once a comparison naming both tips", before, forced.Move.Tip, forced.Rule)
	}
}

// The stale nos are more than the 20 reads an intake makes of one push: results written before
// the window, each at its own commit that holds its issue's merge and that no branch the history
// tells or any window move reaches, so the main push moves a branch that holds more than 20 stored
// nos and the intake leaves some unread. They are read from the main push, as its stale probe.
func TestTheStaleNosOutnumberTheReadsAnIntakeMakesOfAPush(t *testing.T) {
	t.Parallel()
	plan := mustPlanHistory(t, historyFixtureHeads(1500), 1, 120, 400)
	dags := historyDAGs(t, plan)
	merges := map[string]string{}
	for repo, d := range dags {
		for _, pull := range d.repo.Pulls {
			if pull.State == "merged" {
				merges[repo+"#"+strconv.Itoa(pull.Number)] = pull.MergeCommit
			}
		}
	}
	tips := map[string][]string{}
	var mainPush, probe *historyStep
	for i := range plan.Window {
		s := &plan.Window[i]
		if s.Move != nil {
			tips[s.Move.Repository] = append(tips[s.Move.Repository], s.Move.Tip)
			if s.Kind == historyStepPush {
				mainPush = s
			}
		}
		if s.Kind == historyStepStaleOpen {
			probe = s
		}
	}
	var issues []string
	for _, r := range plan.Prewindow.Results {
		if r.Kind != historyResultStaleNo {
			continue
		}
		issues = append(issues, r.Issue)
		d := dags[r.Repo]
		held := d.reaches(r.Commit, merges[r.Repo+"#"+strconv.Itoa(r.Number)])
		reached := slices.ContainsFunc(append(slices.Clone(tips[r.Repo]), d.repo.Branches[historyDefaultBranch]), func(tip string) bool { return d.reaches(tip, r.Commit) })
		if !held || reached {
			t.Errorf("the stale no on %s at %s holds its merge %t and is on a branch a move reaches %t; want held and on none", r.Issue, r.Commit, held, reached)
		}
	}
	if len(issues) <= 20 {
		t.Fatalf("the plan writes %d stale nos; want more than the 20 reads an intake makes of a push", len(issues))
	}
	if mainPush == nil || probe == nil || probe.At != mainPush.At || !slices.Equal(slices.Sorted(slices.Values(probe.Issues)), slices.Sorted(slices.Values(issues))) {
		t.Errorf("the stale probe is %+v and the main push %+v; want the probe at the main push, reading each stale issue", probe, mainPush)
	}
}

// With -capture 0 every issue of a fed or filled head is captured, so the head capture compares
// each event-fed and filled issue with main's.
func TestEveryFedAndFilledIssueIsCaptured(t *testing.T) {
	t.Parallel()
	plan := mustPlanHistory(t, historyFixtureHeads(600), 1, 120, 0)
	captured := map[string]bool{}
	for _, issue := range plan.Issues {
		if issue.Capture {
			captured[issue.Key] = true
		}
	}
	missing := 0
	for _, h := range plan.Heads {
		if h.IssueKey != "" && h.Class != historyClassLeftOut && !captured[h.IssueKey] {
			missing++
		}
	}
	if missing > 0 || len(captured) == 0 {
		t.Errorf("%d fed or filled heads' issues are not captured (%d captured); want each captured", missing, len(captured))
	}
}

// A head the plan cannot show closed and out of the fill's and the backfill's reach is never left
// out: seeded heads that carry no issue facts leave no head out.
func TestNoHeadIsLeftOutWhoseIssueTheFillMayReach(t *testing.T) {
	t.Parallel()
	plan := mustPlanHistory(t, historyFixtureHeads(600), 1, 120, 0)
	for _, h := range plan.Heads {
		if h.Class == historyClassLeftOut {
			t.Errorf("%s#%d of %s is left out with no fact that the fill and the backfill miss its issue", h.Repo, h.Number, h.IssueKey)
		}
	}
}

func historyStaleProbeWindow(t *testing.T, plan resultsHistoryPlan, fake string, tips historyTips) historyWindowRecord {
	t.Helper()
	listener := &historyListenerSpy{secret: "secret"}
	listenerSrv := httptest.NewServer(listener)
	t.Cleanup(listenerSrv.Close)
	_, dispatchSrv := newHistoryDispatchSpy(t)
	w := &historyWindow{plan: plan, idx: newHistoryIndex(plan.History), fake: newHistoryFakeClient(fake), dispatch: newHistoryDispatch(dispatchSrv.URL, "dispatch-token"),
		poster: webhookPoster{client: listenerSrv.Client(), listener: listenerSrv.URL, secret: "secret"}, tips: tips,
		duration: 1500 * time.Millisecond, staleEvery: 20 * time.Millisecond, movedEvery: time.Hour, withheldEvery: time.Hour,
		storedEvery: 10 * time.Millisecond, storedLongest: time.Second, now: time.Now, sleep: sleepUntil, lg: log.New(io.Discard, "", 0)}
	return w.run(context.Background(), time.Now())
}

// The stale reads start only once Dispatch's branch_tips names the tip of the push the stale
// nos follow: where it never does, no stale read is made, and where it does, every stale read
// comes after the time it named that tip.
func TestTheStaleReadsStartOnlyOnceTheMovesTipIsStored(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlanHistory(t, historyFixtureHeads(1500), 1, 120, 400)
	for _, named := range []bool{false, true} {
		fake := historyFakeServer(t, sample)
		if err := newHistoryFakeClient(fake).post(context.Background(), githubfake.HistoryPath, plan.History); err != nil {
			t.Fatalf("tell the fake the history: %v", err)
		}
		tips := func(_ context.Context, repo, branch string) (string, error) {
			if !named {
				return "", nil
			}
			return historyFakeTip(fake, repo, branch), nil
		}
		rec := historyStaleProbeWindow(t, plan, fake, tips)
		stored := map[string]time.Time{}
		for _, s := range rec.Steps {
			if !s.StoredAt.IsZero() {
				stored[s.Tip] = s.StoredAt
			}
		}
		var first time.Time
		for _, s := range rec.Steps {
			if s.Kind == historyStepPush {
				first = stored[s.Tip]
			}
		}
		reads := 0
		for _, r := range rec.Reads {
			if r.Class != historyReadStale {
				continue
			}
			reads++
			if first.IsZero() || r.At.Before(first) {
				t.Errorf("branch_tips named the tip %t: stale read %d of %s at %s, the main push's tip stored at %s; want stale reads only after it", named, r.ID, r.Issue, r.At, first)
			}
		}
		if named && reads == 0 {
			t.Error("branch_tips named each tip and the window made no stale read")
		}
	}
}

// A withheld read records a watch only where the fake's counts hold it both before and after the
// read; a watch the fake does not hold is absent from the read's map, not a measured 0.
func TestAWithheldReadLeavesOutAWatchTheFakeDoesNotHold(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlanHistory(t, historyFixtureHeads(120), 1, 40, 0)
	fake := historyFakeServer(t, sample)
	client := newHistoryFakeClient(fake)
	ctx := context.Background()
	if err := client.post(ctx, githubfake.HistoryPath, plan.History); err != nil {
		t.Fatalf("tell the fake the history: %v", err)
	}
	head := plan.Heads[0]
	armed := githubfake.Rule{ID: "armed", Class: historyPullClass, Repository: head.Repo, Names: []string{strconv.Itoa(head.Number)}}
	if err := client.post(ctx, githubfake.RulesPath, armed); err != nil {
		t.Fatalf("arm %s: %v", armed.ID, err)
	}
	_, dispatchSrv := newHistoryDispatchSpy(t)
	w := &historyWindow{plan: plan, fake: client, dispatch: newHistoryDispatch(dispatchSrv.URL, "dispatch-token"), now: time.Now, lg: log.New(io.Discard, "", 0)}
	r := w.withheldRead(ctx, historyRouteV1, "FIX-1", []string{armed.ID, "never-armed"})
	if n, ok := r.Rules[armed.ID]; !ok || n != 0 {
		t.Errorf("the read records the armed watch as %d (present %t); want a measured 0", n, ok)
	}
	if n, ok := r.Rules["never-armed"]; ok {
		t.Errorf("the read records a watch the fake does not hold as %d; want it absent", n)
	}
}

// The window's webhook sender sends no pull_request or merge_group delivery of a repository the
// history models, whose refs and commits it would make up; it still sends them for a repository the
// history does not model.
func TestTheSenderSendsNoPullRequestOrMergeGroupOfAModelledRepository(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	got := map[string]map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Repository struct {
				FullName string `json:"full_name"`
			} `json:"repository"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		if got[body.Repository.FullName] == nil {
			got[body.Repository.FullName] = map[string]int{}
		}
		got[body.Repository.FullName][r.Header.Get("X-GitHub-Event")]++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	rec := &webhooksRecord{Answered: map[string]int{}, statuses: map[string]*webhooksSent{}}
	run := webhookRun{plan: webhookPlan{sent: []webhookPlanned{{"pull_request", "opened", 0.5}, {"merge_group", "checks_requested", 0.5}}, total: 1},
		replicas: [][]prHead{{testHead("acme/widgets", 7), testHead("acme/gears", 8)}}, copies: 1, run: 1_700_000_000, seed: 7, inflight: 1 << 20,
		modelled: map[string]bool{"acme/widgets": true}, poster: webhookPoster{client: srv.Client(), listener: srv.URL, secret: "s"},
		sleep: func(context.Context, time.Time) bool { return true }}
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	run.send(context.Background(), start, start.Add(2*time.Minute), rec)
	mu.Lock()
	defer mu.Unlock()
	if len(got["acme/widgets"]) != 0 || got["acme/gears"]["pull_request"] == 0 || got["acme/gears"]["merge_group"] == 0 {
		t.Errorf("the sender sent %v; want no delivery of the modelled acme/widgets, and both events of acme/gears", got)
	}
}
