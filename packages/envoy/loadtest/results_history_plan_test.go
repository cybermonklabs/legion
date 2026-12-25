package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

var historyFixtureRepos = []string{"acme/widgets", "acme/gears"}

var historyFixtureReadAt = time.Date(2027, 2, 1, 12, 0, 0, 0, time.UTC)

func historyFixtureHeads(n int) []prHead {
	sample, err := githubfake.DefaultSample()
	if err != nil {
		panic(err)
	}
	numbers := map[string]int{}
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	heads := make([]prHead, 0, n)
	for i := range n {
		k := i * 4 / 5
		repo := historyFixtureRepos[k%2]
		numbers[repo]++
		sha := fmt.Sprintf("%040x", 0xabc000000+i)
		h := prHead{Repo: repo, Number: 100 + numbers[repo], SHA: sha, State: "open",
			IssueKey: "FIX-" + strconv.Itoa(k+1), BaseRef: "main", HeadRef: "fix-" + strconv.Itoa(i), Title: "Fix " + strconv.Itoa(k+1),
			CheckRuns: sample.CheckRunCount(sha)}
		switch i % 10 {
		case 6, 7, 8:
			h.State = "merged"
			if i%3 == 0 {
				h.MergeCommit = fmt.Sprintf("%040x", 0xdef000000+i)
			}
			if i%4 != 0 {
				h.MergedAt = at.Add(time.Duration(i) * time.Minute)
			}
		case 9:
			h.State = "closed"
		}
		switch {
		case i%29 == 0:
			h.BaseRef = "feature-" + strconv.Itoa(i)
		case i%13 == 0:
			h.BaseRef = "release"
		case i%17 == 0:
			h.BaseRef = ""
		}
		if i%11 == 0 {
			h.HeadRef = ""
		}
		if i%9 == 0 {
			h.Title = ""
		}
		if k%15 == 7 {
			h.IssueKey = ""
		}
		heads = append(heads, h)
	}
	return heads
}

func historyFixtureSeeded(n int) seededHeads {
	seeded := seededHeads{Multiple: 1, ReadAt: historyFixtureReadAt, Heads: historyFixtureHeads(n)}
	seen := map[string]bool{}
	for _, h := range seeded.Heads {
		if h.IssueKey == "" || seen[h.IssueKey] {
			continue
		}
		seen[h.IssueKey] = true
		k, _ := strconv.Atoi(strings.TrimPrefix(h.IssueKey, "FIX-"))
		issue := seededIssue{Key: h.IssueKey}
		if k%3 == 0 {
			closed := historyFixtureReadAt.Add(-60 * 24 * time.Hour)
			if k%9 == 0 {
				closed = historyFixtureReadAt.Add(-5 * 24 * time.Hour)
			}
			issue.ClosedAt = &closed
		}
		if k%7 == 0 {
			issue.ExternalLinks = 1
		}
		if k%2 == 0 {
			issue.VerificationChecks = 3
		}
		seeded.Issues = append(seeded.Issues, issue)
	}
	return seeded
}

func mustPlanHistory(t *testing.T, heads []prHead, seed uint64, results, capture int) resultsHistoryPlan {
	t.Helper()
	return mustPlanSeeded(t, seededHeads{Heads: heads}, seed, results, capture)
}

func mustPlanSeeded(t *testing.T, seeded seededHeads, seed uint64, results, capture int) resultsHistoryPlan {
	t.Helper()
	plan, err := planResultsHistory(seeded, seed, results, capture)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return plan
}

type historyDAG struct {
	repo     githubfake.RepositoryHistory
	position map[string]int
	parents  map[string][]string
}

func historyDAGs(t *testing.T, plan resultsHistoryPlan) map[string]historyDAG {
	t.Helper()
	dags := map[string]historyDAG{}
	for _, r := range plan.History.Repositories {
		d := historyDAG{repo: r, position: map[string]int{}, parents: map[string][]string{}}
		for i, c := range r.Commits {
			if _, twice := d.position[c.SHA]; twice {
				t.Errorf("%s holds commit %s twice", r.Repository, c.SHA)
			}
			for _, parent := range c.Parents {
				if _, before := d.position[parent]; !before {
					t.Errorf("%s holds commit %s before its parent %s", r.Repository, c.SHA, parent)
				}
			}
			d.position[c.SHA] = i
			d.parents[c.SHA] = c.Parents
		}
		dags[r.Repository] = d
	}
	return dags
}

func (d historyDAG) reaches(tip, sha string) bool {
	return d.ancestry(tip)[sha]
}

func (d historyDAG) ancestry(tip string) map[string]bool {
	seen := map[string]bool{}
	queue := []string{tip}
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if !seen[c] {
			seen[c] = true
			queue = append(queue, d.parents[c]...)
		}
	}
	return seen
}

func historyResultsOf(plan resultsHistoryPlan) []historyResult {
	results := slices.Clone(plan.Prewindow.Results)
	for _, s := range plan.Window {
		if s.Result != nil {
			results = append(results, *s.Result)
		}
	}
	return results
}

// The plan is a pure function of the seeded heads, their issues' facts and the seed: two plans of
// the same input, its heads in any order, are the same bytes, and another seed chooses anew.
func TestTheHistoryPlanIsAPureFunctionOfTheHeadsAndTheSeed(t *testing.T) {
	t.Parallel()
	seeded := historyFixtureSeeded(600)
	shuffled := seeded
	shuffled.Heads = slices.Clone(seeded.Heads)
	rand.New(rand.NewPCG(3, 4)).Shuffle(len(shuffled.Heads), func(i, j int) { shuffled.Heads[i], shuffled.Heads[j] = shuffled.Heads[j], shuffled.Heads[i] })
	first, err := json.Marshal(mustPlanSeeded(t, seeded, 1, 120, 0))
	if err != nil {
		t.Fatal(err)
	}
	again, err := json.Marshal(mustPlanSeeded(t, shuffled, 1, 120, 0))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, again) {
		t.Error("two plans of the same heads and seed differ")
	}
	one, other := mustPlanSeeded(t, seeded, 1, 120, 0), mustPlanSeeded(t, seeded, 2, 120, 0)
	moved := 0
	for i := range one.Heads {
		if one.Heads[i].Class != other.Heads[i].Class {
			moved++
		}
	}
	if moved == 0 {
		t.Error("seeds 1 and 2 class every head alike; want the seed to choose the classes")
	}
}

type historyFixtureIssue struct {
	facts seededIssue
	heads []prHead
}

func historyFixtureIssues(seeded seededHeads) map[string]*historyFixtureIssue {
	issues := map[string]*historyFixtureIssue{}
	for _, f := range seeded.Issues {
		issues[f.Key] = &historyFixtureIssue{facts: f}
	}
	for _, h := range seeded.Heads {
		if issue := issues[h.IssueKey]; issue != nil {
			issue.heads = append(issue.heads, h)
		}
	}
	return issues
}

func (issue *historyFixtureIssue) heldMerge() bool {
	return slices.ContainsFunc(issue.heads, func(h prHead) bool { return h.State == "merged" })
}

func (issue *historyFixtureIssue) fillReaches(readAt time.Time) bool {
	f := issue.facts
	return f.ClosedAt == nil || f.ExternalLinks > 0 || (readAt.Sub(*f.ClosedAt) < 30*24*time.Hour && issue.heldMerge())
}

func (issue *historyFixtureIssue) backfillReaches(readAt time.Time) bool {
	return slices.ContainsFunc(issue.heads, func(h prHead) bool {
		return h.State == "open" || (h.State == "merged" && (h.MergedAt.IsZero() || readAt.Sub(h.MergedAt) < 30*24*time.Hour))
	})
}

// Each issue's heads share one class. A left-out issue is one that neither the history fill (open
// issues, issues with explicit links, issues closed in the last 30 days that hold a merged pull
// request) nor the CI backfill (open heads, heads merged in the last 30 days) reaches, and that
// already holds a Verification check; at most one issue in twenty is left out, and the plan
// counts the issues that qualify and why the others do not. An issue left to the fill is one the
// fill reaches. A left-out head is in no event, no CI delivery and no result, and is watched; a
// head left to the fill gets CI and no pull_request, merge_group or push event; no closed issue
// gets a document; and only issues with planned results get one.
func TestTheHistoryPlanLeavesOutOnlyHeadsNeitherTheFillNorTheBackfillReaches(t *testing.T) {
	t.Parallel()
	seeded := historyFixtureSeeded(1200)
	plan := mustPlanSeeded(t, seeded, 1, 120, 0)
	issues := historyFixtureIssues(seeded)
	classOf := map[string]string{}
	for _, h := range plan.Heads {
		if h.IssueKey == "" {
			if h.Class != historyClassFed {
				t.Errorf("%s#%d names no issue and is %s; want it fed", h.Repo, h.Number, h.Class)
			}
			continue
		}
		if class, ok := classOf[h.IssueKey]; ok && class != h.Class {
			t.Errorf("the heads of %s are classed %s and %s; want one class for an issue", h.IssueKey, class, h.Class)
		}
		classOf[h.IssueKey] = h.Class
	}
	qualified, leftOut := 0, 0
	for key, issue := range issues {
		qualifies := issue.facts.ClosedAt != nil && !issue.fillReaches(seeded.ReadAt) && !issue.backfillReaches(seeded.ReadAt) &&
			issue.facts.VerificationChecks > 0
		if qualifies {
			qualified++
		}
		switch classOf[key] {
		case historyClassLeftOut:
			leftOut++
			if !qualifies {
				t.Errorf("%s is left out, and the fill or the backfill reaches it or it holds no check: %+v, heads %+v", key, issue.facts, issue.heads)
			}
		case historyClassFill:
			if !issue.fillReaches(seeded.ReadAt) {
				t.Errorf("%s is left to the fill, which does not reach it: %+v", key, issue.facts)
			}
		}
	}
	if qualified == 0 || leftOut == 0 || leftOut > len(issues)/20+1 || plan.LeftOut.Issues != leftOut || plan.LeftOut.Eligible != qualified {
		t.Errorf("%d of %d issues qualify and %d are left out (the plan says %d of %d); want some, at most one in twenty", qualified, len(issues), leftOut, plan.LeftOut.Issues, plan.LeftOut.Eligible)
	}
	if plan.LeftOut.ReadAt != seeded.ReadAt || plan.LeftOut.Rule == "" || len(plan.LeftOut.Refused) == 0 {
		t.Errorf("the plan records the left-out choice as %+v; want the read time, the rule and the refusals", plan.LeftOut)
	}
	class := map[string]string{}
	headOf := map[string]string{}
	for _, h := range plan.Heads {
		id := h.Repo + "#" + strconv.Itoa(h.Number)
		class[id], headOf[h.Repo+"@"+h.SHA] = h.Class, id
	}
	for _, e := range plan.Prewindow.Events {
		if e.Kind == "push" {
			for _, sha := range e.Commits {
				if id, ok := headOf[e.Repo+"@"+sha]; ok && class[id] != historyClassFed {
					t.Errorf("a push carries %s, the head of %s, which is %s", sha, id, class[id])
				}
			}
			continue
		}
		if c := class[e.Repo+"#"+strconv.Itoa(e.Number)]; c != historyClassFed {
			t.Errorf("the %s %s event names %s#%d, which is %s; want events of fed heads alone", e.Kind, e.Action, e.Repo, e.Number, c)
		}
	}
	ci := map[string]bool{}
	for _, c := range plan.Prewindow.CIHeads {
		ci[c.Repo+"#"+strconv.Itoa(c.Number)] = true
	}
	watched := map[string]bool{}
	for _, rule := range plan.Watches {
		for _, name := range rule.Names {
			watched[rule.Repository+"@"+name] = true
		}
	}
	for _, h := range plan.Heads {
		id := h.Repo + "#" + strconv.Itoa(h.Number)
		switch {
		case h.Class == historyClassLeftOut && ci[id]:
			t.Errorf("left-out %s gets CI deliveries", id)
		case h.Class != historyClassLeftOut && h.CheckRuns > 0 && !ci[id]:
			t.Errorf("%s %s draws %d runs and gets no CI", h.Class, id, h.CheckRuns)
		case h.Class == historyClassLeftOut && (!watched[h.Repo+"@"+h.SHA] || !watched[h.Repo+"@"+strconv.Itoa(h.Number)]):
			t.Errorf("left-out %s is watched by its sha %t and its number %t; want both", id, watched[h.Repo+"@"+h.SHA], watched[h.Repo+"@"+strconv.Itoa(h.Number)])
		}
	}
	written := map[string]bool{}
	for _, r := range historyResultsOf(plan) {
		written[r.Issue] = true
		if classOf[r.Issue] == historyClassLeftOut || issues[r.Issue].facts.ClosedAt != nil {
			t.Errorf("the plan writes a %s result on %s, which is %s (facts %+v)", r.Kind, r.Issue, classOf[r.Issue], issues[r.Issue].facts)
		}
	}
	withheld := 0
	for _, issue := range plan.Issues {
		if issue.Document != written[issue.Key] {
			t.Errorf("%s gets a document %t and holds planned results %t; want a document exactly where a result is written", issue.Key, issue.Document, written[issue.Key])
		}
		if issue.Withheld {
			withheld++
			if issue.Class != historyClassLeftOut {
				t.Errorf("%s is read withheld and is %s", issue.Key, issue.Class)
			}
		}
	}
	if withheld == 0 {
		t.Error("no left-out issue is read withheld")
	}
}

// Every issue of a seeded head, fed, filled or left out, is captured with -capture 0, and a
// positive -capture caps the captured issues.
func TestTheHistoryPlanCapturesEveryIssueOfASeededHead(t *testing.T) {
	t.Parallel()
	seeded := historyFixtureSeeded(600)
	keys := map[string]bool{}
	for _, h := range seeded.Heads {
		if h.IssueKey != "" {
			keys[h.IssueKey] = true
		}
	}
	plan := mustPlanSeeded(t, seeded, 1, 120, 0)
	captured := map[string]bool{}
	for _, issue := range plan.Issues {
		if issue.Capture {
			captured[issue.Key] = true
		}
	}
	for key := range keys {
		if !captured[key] {
			t.Errorf("%s holds a seeded head and is not captured", key)
		}
	}
	capped := mustPlanSeeded(t, seeded, 1, 120, 25)
	n := 0
	for _, issue := range capped.Issues {
		if issue.Capture {
			n++
		}
	}
	if n != 25 {
		t.Errorf("-capture 25 captures %d issues", n)
	}
}

// The plan's counts are what it holds: the seeded heads, the whole heads and their runs, each
// event by kind (the CI deliveries as the feed builds them from the fake's CI of each whole head),
// each result by kind, the moves, the issues and the commits.
func TestTheHistoryPlanCountsWhatItHolds(t *testing.T) {
	t.Parallel()
	seeded := historyFixtureSeeded(1500)
	plan := mustPlanSeeded(t, seeded, 1, 120, 0)
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	idx := newHistoryIndex(plan.History)
	events := map[string]int{}
	whole, runs := 0, 0
	for _, head := range plan.Prewindow.CIHeads {
		pull, err := idx.pull(head.Repo, head.Number)
		if err != nil {
			t.Fatal(err)
		}
		deliveries, err := historyCIDeliveries(githubfake.HeadCIOf(sample, head.Repo, head.SHA, historyFixtureReadAt), pull, idx.defaults[head.Repo])
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range deliveries {
			events[d.event]++
		}
		whole++
	}
	runs = events["check_run"]
	results := map[string]int{}
	moves, commits := 0, 0
	for _, e := range plan.Prewindow.Events {
		events[e.Kind]++
	}
	for _, r := range historyResultsOf(plan) {
		results[r.Kind]++
	}
	for _, s := range plan.Window {
		for _, e := range s.Events {
			events[e.Kind]++
		}
		if s.Move != nil {
			moves++
		}
	}
	for _, r := range plan.History.Repositories {
		commits += len(r.Commits)
	}
	c := plan.Counts
	if c.SeededHeads != len(seeded.Heads) || c.WholeHeads != whole || c.Runs != runs || c.FedHeads+c.FillHeads+c.LeftOutHeads != len(seeded.Heads) ||
		c.BranchMoves != moves || c.Commits != commits || c.Issues != len(plan.Issues) || c.Watches != len(plan.Watches) {
		t.Errorf("counts %+v; want %d seeded, %d whole with %d runs, %d moves, %d commits, %d issues, %d watches",
			c, len(seeded.Heads), whole, runs, moves, commits, len(plan.Issues), len(plan.Watches))
	}
	if fmt.Sprint(c.Events) != fmt.Sprint(events) || fmt.Sprint(c.Results) != fmt.Sprint(results) {
		t.Errorf("counts events %v and results %v; want %v and %v", c.Events, c.Results, events, results)
	}
	total := 0
	for _, n := range results {
		total += n
	}
	if total != 120 {
		t.Errorf("the plan writes %d results; want the -results 120", total)
	}
	for _, kind := range []string{historyResultAtHead, historyResultHoldsMerge, historyResultLacksMerge, historyResultOffBranch,
		historyResultStaleNo, historyResultBeforeMerge, historyResultAfterMerge, historyResultRefusedWrite} {
		if results[kind] == 0 {
			t.Errorf("the plan writes no %s result", kind)
		}
	}
	if c.LatePushes != 1 || c.CompleteIssues == 0 || c.MovedIssues == 0 || c.StaleIssues != results[historyResultStaleNo] {
		t.Errorf("counts %d late pushes, %d complete, %d moved and %d stale issues; want 1 late push, some of each, a stale issue per stale no",
			c.LatePushes, c.CompleteIssues, c.MovedIssues, c.StaleIssues)
	}
}

// The history is one DAG each read and event agrees with: each commit after its parents, each
// pull request's commits in it with its head last at the seeded sha, each merge commit's parents
// the base before it and the head, each branch at one of its commits; each result's commit in it,
// where its kind says; each result marked carried is off its branch as told and under the tip of
// the move it names; the forced push drops one commit no result names, and its rule refuses once
// the comparison of its own old tip and new tip alone; the late pushes are fed in reverse order;
// and the stale nos, more than the intake's 20 reads of a push, each hold their merge and are on no
// branch any move reaches, read from when the main push's tip is stored.
func TestTheHistoryPlansHistoryIsOneDAG(t *testing.T) {
	t.Parallel()
	seeded := historyFixtureSeeded(1500)
	plan := mustPlanSeeded(t, seeded, 1, 120, 0)
	dags := historyDAGs(t, plan)
	headSHA := map[string]string{}
	for _, h := range seeded.Heads {
		headSHA[h.Repo+"#"+strconv.Itoa(h.Number)] = h.SHA
	}
	merges := map[string]string{}
	for repo, d := range dags {
		for branch, tip := range d.repo.Branches {
			if _, ok := d.position[tip]; !ok {
				t.Errorf("%s's branch %s is at %s, which the history does not hold", repo, branch, tip)
			}
		}
		for _, pull := range d.repo.Pulls {
			id := repo + "#" + strconv.Itoa(pull.Number)
			for _, c := range pull.Commits {
				if _, ok := d.position[c]; !ok {
					t.Errorf("%s's commit %s is not in the history", id, c)
				}
			}
			if last := pull.Commits[len(pull.Commits)-1]; last != headSHA[id] {
				t.Errorf("%s's last commit is %s; want its seeded head %s", id, last, headSHA[id])
			}
			if pull.State == "merged" {
				parents := d.parents[pull.MergeCommit]
				if len(parents) != 2 || parents[1] != headSHA[id] {
					t.Errorf("%s's merge commit %s has the parents %v; want the base before it and the head %s", id, pull.MergeCommit, parents, headSHA[id])
				}
				merges[id] = pull.MergeCommit
			}
		}
	}
	window := ""
	var mainTips []string
	var mainPush, forcedStep, staleStep *historyStep
	var late []*historyStep
	moveTips := map[string][]string{}
	for i := range plan.Window {
		s := &plan.Window[i]
		if i > 0 && s.At < plan.Window[i-1].At || s.At <= 0 || s.At >= 1 {
			t.Errorf("step %d (%s) is at %g; want steps in order inside the window", i, s.Kind, s.At)
		}
		if s.Kind == historyStepStaleOpen {
			staleStep = s
		}
		if s.Move == nil {
			continue
		}
		moveTips[s.Move.Repository] = append(moveTips[s.Move.Repository], s.Move.Tip)
		if s.Move.Branch != historyDefaultBranch || s.Kind == historyStepBasePush {
			continue
		}
		window = s.Move.Repository
		switch s.Kind {
		case historyStepPush:
			mainPush = s
		case historyStepForced:
			forcedStep = s
			if s.Rule == nil || s.Rule.Times != 1 || s.Rule.Status == 0 || s.Rule.Match != githubfake.RuleMatchAll ||
				!slices.Equal(slices.Sorted(slices.Values(s.Rule.Names)), slices.Sorted(slices.Values([]string{mainTips[len(mainTips)-1], s.Move.Tip}))) {
				t.Errorf("the forced push arms %+v; want a rule that refuses once the comparison of its old tip %s and its tip %s, both named", s.Rule, mainTips[len(mainTips)-1], s.Move.Tip)
			}
		case historyStepLatePush:
			late = append(late, s)
		}
		mainTips = append(mainTips, s.Move.Tip)
	}
	if mainPush == nil || forcedStep == nil || len(late) != 2 || staleStep == nil {
		t.Fatalf("the window holds no main push, forced push, two late pushes or stale probe: %+v", plan.Window)
	}
	d := dags[window]
	mainTold := d.repo.Branches[historyDefaultBranch]
	for _, sha := range mainPush.Events[0].Commits {
		if d.reaches(mainTold, sha) || !d.reaches(mainPush.Move.Tip, sha) {
			t.Errorf("follow-up %s: on main as told %t, under the push's tip %t; want it off main until the push carries it", sha, d.reaches(mainTold, sha), d.reaches(mainPush.Move.Tip, sha))
		}
	}
	forcedFrom := forcedStep.Events[0].Before
	dropped := []string{}
	kept := d.ancestry(forcedStep.Move.Tip)
	for sha := range d.ancestry(forcedFrom) {
		if !kept[sha] {
			dropped = append(dropped, sha)
		}
	}
	results := historyResultsOf(plan)
	if len(dropped) != 1 {
		t.Errorf("the forced push from %s to %s drops %v; want one commit", forcedFrom, forcedStep.Move.Tip, dropped)
	}
	for _, r := range results {
		if slices.Contains(dropped, r.Commit) {
			t.Errorf("the forced push drops %s, at which the %s result on %s is written", r.Commit, r.Kind, r.Issue)
		}
	}
	if len(late[1].Events) != 2 || late[1].Events[0].After != late[1].Move.Tip || late[1].Events[1].After != late[0].Move.Tip ||
		late[1].Events[1].Before != forcedStep.Move.Tip || d.parents[late[1].Move.Tip][0] != late[0].Move.Tip {
		t.Errorf("the late pushes are %+v then %+v; want the move to L1, then the move to L2 feeding L2's push before L1's", late[0], late[1])
	}
	staleIssues := map[string]bool{}
	carried := 0
	for _, r := range results {
		rd := dags[r.Repo]
		if _, ok := rd.position[r.Commit]; !ok {
			t.Errorf("the %s result on %s is at %s, which %s's history does not hold", r.Kind, r.Issue, r.Commit, r.Repo)
			continue
		}
		merge := merges[r.Repo+"#"+strconv.Itoa(r.Number)]
		if r.Carried != "" {
			carried++
			if rd.reaches(rd.repo.Branches[historyDefaultBranch], r.Commit) || !rd.reaches(r.Carried, r.Commit) || !slices.Contains(moveTips[r.Repo], r.Carried) {
				t.Errorf("the %s result on %s at %s is marked carried by %s; want it off main as told and under that move's tip", r.Kind, r.Issue, r.Commit, r.Carried)
			}
		}
		switch r.Kind {
		case historyResultAtHead, historyResultBeforeMerge:
			if r.Commit != headSHA[r.Repo+"#"+strconv.Itoa(r.Number)] {
				t.Errorf("the %s result on %s is at %s; want the head of #%d", r.Kind, r.Issue, r.Commit, r.Number)
			}
		case historyResultHoldsMerge, historyResultRefusedWrite:
			if !rd.reaches(r.Commit, merge) {
				t.Errorf("the %s result on %s is at %s, which does not hold the merge %s", r.Kind, r.Issue, r.Commit, merge)
			}
		case historyResultLacksMerge:
			if merge == "" || rd.reaches(r.Commit, merge) {
				t.Errorf("the %s result on %s is at %s, which holds the merge %q", r.Kind, r.Issue, r.Commit, merge)
			}
		case historyResultOffBranch:
			if r.Carried == "" {
				t.Errorf("the off-branch result on %s at %s names no move that carries it", r.Issue, r.Commit)
			}
		case historyResultStaleNo:
			staleIssues[r.Issue] = true
			if !rd.reaches(r.Commit, merge) || rd.reaches(rd.repo.Branches[historyDefaultBranch], r.Commit) ||
				slices.ContainsFunc(moveTips[r.Repo], func(tip string) bool { return rd.reaches(tip, r.Commit) }) {
				t.Errorf("the stale no on %s at %s: holds its merge %t; want it held, and on no branch a move reaches", r.Issue, r.Commit, rd.reaches(r.Commit, merge))
			}
		}
		if r.Kind == historyResultRefusedWrite && (r.Refuse == nil || !slices.Contains(r.Refuse.Names, r.Commit) || !slices.Contains(r.Refuse.Names, merge) || r.Refuse.Times != 1) {
			t.Errorf("the refused write arms %+v; want a rule that refuses once the comparison of %s and %s", r.Refuse, r.Commit, merge)
		}
	}
	if len(staleIssues) <= 20 || carried == 0 {
		t.Errorf("the plan writes stale nos on %d issues and %d carried results; want more than 20 and some", len(staleIssues), carried)
	}
	if staleStep.At != mainPush.At || staleStep.After != mainPush.Move.Tip || len(staleStep.Issues) != len(staleIssues) {
		t.Errorf("the stale probe %+v; want it at the main push, after its tip %s is stored, reading the %d stale issues", staleStep, mainPush.Move.Tip, len(staleIssues))
	}
}

// A plan of thirty thousand heads holds each of them, in a history of every pull request's commits.
func TestTheHistoryPlanHoldsTensOfThousandsOfHeads(t *testing.T) {
	t.Parallel()
	seeded := historyFixtureSeeded(30000)
	plan := mustPlanSeeded(t, seeded, 1, 120, 0)
	pulls := 0
	for _, r := range plan.History.Repositories {
		pulls += len(r.Pulls)
	}
	if plan.Counts.SeededHeads != len(seeded.Heads) || pulls != len(seeded.Heads) || plan.Counts.Commits < 2*len(seeded.Heads) {
		t.Errorf("a plan of %d heads holds %d seeded heads, %d pull requests and %d commits", len(seeded.Heads), plan.Counts.SeededHeads, pulls, plan.Counts.Commits)
	}
}

// loadgen results-history-plan writes the plan and prints each of its counts on a line of its own.
func TestTheHistoryPlansDryRunPrintsItsCounts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	seeded := historyFixtureSeeded(300)
	b, err := json.Marshal(seeded)
	if err != nil {
		t.Fatal(err)
	}
	headsPath, planPath := filepath.Join(dir, "seeded-heads.json"), filepath.Join(dir, resultsHistoryPlanFile)
	if err := os.WriteFile(headsPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runResultsHistoryPlanTo([]string{"-heads", headsPath, "-out", planPath, "-results", "40", "-capture", "50"}, &out); err != nil {
		t.Fatalf("results-history-plan: %v", err)
	}
	plan, err := readResultsHistoryPlan(planPath)
	if err != nil {
		t.Fatal(err)
	}
	printed := map[string]int{}
	scanner := bufio.NewScanner(&out)
	for scanner.Scan() {
		name, value, ok := strings.Cut(scanner.Text(), " ")
		n, err := strconv.Atoi(value)
		if !ok || err != nil {
			t.Fatalf("the dry run printed %q; want a name and a count", scanner.Text())
		}
		printed[name] = n
	}
	if printed["seeded_heads"] != len(seeded.Heads) || printed["whole_heads"] != plan.Counts.WholeHeads || printed["capture_issues"] != plan.Counts.CaptureIssues ||
		printed["events.push"] != plan.Counts.Events["push"] || printed["results.at_head"] != plan.Counts.Results["at_head"] {
		t.Errorf("the dry run printed %v; want the plan's counts %+v of %d heads", printed, plan.Counts, len(seeded.Heads))
	}
	if plan.Counts.CaptureIssues != 50 || plan.LeftOut.ReadAt != historyFixtureReadAt {
		t.Errorf("the plan captures %d issues and read its facts at %s; want the -capture 50 and the seeded heads' %s", plan.Counts.CaptureIssues, plan.LeftOut.ReadAt, historyFixtureReadAt)
	}
}
