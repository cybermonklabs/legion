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
	"strings"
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
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	fake := historyFakeServer(t, sample)
	ctx := context.Background()
	client := newHistoryFakeClient(fake)
	if err := client.post(ctx, githubfake.HistoryPath, plan.History); err != nil {
		t.Fatalf("tell the fake the history: %v", err)
	}
	if err := client.post(ctx, githubfake.RulesPath, *forced.Rule); err != nil {
		t.Fatalf("arm the forced push's rule: %v", err)
	}
	compare := func(base, head string) int {
		t.Helper()
		resp, err := http.Get(fake + "/repos/" + forced.Move.Repository + "/compare/" + base + "..." + head)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	late := ""
	for _, s := range plan.Window {
		if s.Kind == historyStepLatePush {
			late = s.Move.Tip
		}
	}
	if got := compare(before, late); got != http.StatusOK {
		t.Errorf("a comparison of %s and the late push's tip %s answered %d; want 200, since the rule names both of its own tips", before, late, got)
	}
	if got := compare(before, forced.Move.Tip); got != http.StatusBadGateway {
		t.Errorf("the intake's comparison of %s and %s answered %d; want the rule's %d once", before, forced.Move.Tip, got, http.StatusBadGateway)
	}
	if got := compare(before, forced.Move.Tip); got != http.StatusOK {
		t.Errorf("the retry of the comparison of %s and %s answered %d; want 200, since the rule refuses once", before, forced.Move.Tip, got)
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

// The window's webhook sender builds each pull_request and merge_group delivery of a modelled
// repository from the told history: the closed action draws a merged or closed pull request of
// the history and carries its merge, every other action an open one, each body carries the
// history's head sha and refs, and each merge group carries the commit the fake made on its
// base's tip. A repository the history does not model keeps the made-up bodies.
func TestTheSenderBuildsTheModelledRepositorysDeliveriesFromTheHistory(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlanSeeded(t, historyFixtureSeeded(300), 1, 40, 0)
	fake := historyFakeServer(t, sample)
	client := newHistoryFakeClient(fake)
	ctx := context.Background()
	if err := client.post(ctx, githubfake.HistoryPath, plan.History); err != nil {
		t.Fatalf("tell the fake the history: %v", err)
	}
	modelled := plan.History.Repositories[0].Repository
	var fed prHead
	for _, h := range plan.Heads {
		if h.Repo == modelled && h.Class == historyClassFed && fed.Number == 0 {
			fed = prHead{Repo: h.Repo, Number: h.Number, SHA: h.SHA, State: h.State}
		}
	}
	if fed.Number == 0 {
		t.Fatal("the plan feeds no head of the modelled repository")
	}
	commits, pulls := map[string]bool{}, map[int]githubfake.Pull{}
	for _, c := range plan.History.Repositories[0].Commits {
		commits[c.SHA] = true
	}
	for _, p := range plan.History.Repositories[0].Pulls {
		pulls[p.Number] = p
	}
	var mu sync.Mutex
	got := map[string][]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		got[r.Header.Get("X-GitHub-Event")] = append(got[r.Header.Get("X-GitHub-Event")], body)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	history, replicas, _ := webhookHistoryOf(plan, [][]prHead{{fed, testHead("acme/outside", 8)}}, fake)
	rec := &webhooksRecord{Answered: map[string]int{}, statuses: map[string]*webhooksSent{}}
	run := webhookRun{plan: webhookPlan{sent: []webhookPlanned{{"pull_request", "closed", 0.34}, {"pull_request", "opened", 0.33}, {"merge_group", "checks_requested", 0.33}}, total: 2},
		replicas: replicas, copies: 1, run: 1_700_000_000, seed: 7, inflight: 1 << 20, history: history,
		poster: webhookPoster{client: srv.Client(), listener: srv.URL, secret: "s"}, sleep: func(context.Context, time.Time) bool { return true }}
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	run.send(ctx, start, start.Add(2*time.Minute), rec)
	mu.Lock()
	defer mu.Unlock()
	if len(got["pull_request"]) == 0 || len(got["merge_group"]) == 0 {
		t.Fatalf("the sender sent %d pull_request and %d merge_group deliveries; want both", len(got["pull_request"]), len(got["merge_group"]))
	}
	for _, body := range got["pull_request"] {
		repo := body["repository"].(map[string]any)["full_name"].(string)
		if repo != modelled {
			continue
		}
		pr := body["pull_request"].(map[string]any)
		pull, held := pulls[int(pr["number"].(float64))]
		head := pr["head"].(map[string]any)
		if !held || head["sha"] != pull.Commits[len(pull.Commits)-1] || head["ref"] != pull.HeadRef || pr["base"].(map[string]any)["ref"] != pull.BaseRef || pr["title"] != pull.Title {
			t.Errorf("a %s delivery of %s carries %+v; want the history's pull request %+v", body["action"], repo, pr, pull)
		}
		if body["action"] == "closed" && pull.State == "merged" && (pr["merged"] != true || pr["merge_commit_sha"] != pull.MergeCommit) {
			t.Errorf("the closed delivery of %s #%d carries merged %v and %v; want the history's merge %s", repo, pull.Number, pr["merged"], pr["merge_commit_sha"], pull.MergeCommit)
		}
		if body["action"] != "closed" && pull.State != "open" {
			t.Errorf("the %s delivery of %s draws the %s pull request #%d; want an open one", body["action"], repo, pull.State, pull.Number)
		}
	}
	for _, body := range got["merge_group"] {
		if body["repository"].(map[string]any)["full_name"] != modelled {
			continue
		}
		group := body["merge_group"].(map[string]any)
		base, _ := group["base_ref"].(string)
		tip := historyFakeTip(fake, modelled, strings.TrimPrefix(base, "refs/heads/"))
		if group["base_sha"] != tip || commits[group["head_sha"].(string)] {
			t.Errorf("a merge group of %s carries the base %v and the head %v; want the fake's tip %s of %s and a commit the told history does not hold",
				modelled, group["base_sha"], group["head_sha"], tip, base)
		}
	}
	if len(got["pull_request"]) == 0 {
		t.Error("the sender sent no pull_request delivery of the repository the history does not model")
	}
}
