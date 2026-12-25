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

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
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
		switch {
		case k%23 == 0:
		case k%23 == 1:
			h.AttributionRule = delivery.AttributionRuleVersion - 1
			h.CheckedAt = new(historyFixtureReadAt.Add(-time.Hour))
		default:
			h.AttributionRule = delivery.AttributionRuleVersion
			h.CheckedAt = new(historyFixtureReadAt.Add(-time.Hour))
		}
		heads = append(heads, h)
	}
	return heads
}

func historyFixtureWritten(seeded seededHeads) historyWrittenRecord {
	repo := historyFixtureRepos[0]
	number := 0
	for _, h := range seeded.Heads {
		if h.Repo == repo {
			number = max(number, h.Number)
		}
	}
	rec := historyWrittenRecord{Schema: resultsHistorySchema, WrittenAt: historyFixtureReadAt, Project: "WRIT", ArtifactID: "artifact-1",
		Checks: []string{historyCheckIDs.CI, historyCheckIDs.BeforeMerge, historyCheckIDs.AfterMerge}}
	rec.historyWritten = historyWritten{Key: "WRIT-1", Repo: repo, Number: number + 1, Title: "WRIT-1: a change merged long ago",
		HeadRef: "loadgen-written", BaseRef: historyDefaultBranch, SHA: historyPlanSHA(repo, "written head"), MergeCommit: historyPlanSHA(repo, "written merge"),
		MergedAt: historyFixtureReadAt.Add(-60 * 24 * time.Hour), ClosedAt: historyFixtureReadAt.Add(-45 * 24 * time.Hour),
		CheckedAt: historyFixtureReadAt, AttributionRule: delivery.AttributionRuleVersion}
	return rec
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
	return mustPlanWritten(t, seeded, historyFixtureWritten(seeded), seed, results, capture)
}

func mustPlanWritten(t *testing.T, seeded seededHeads, written historyWrittenRecord, seed uint64, results, capture int) resultsHistoryPlan {
	t.Helper()
	plan, err := planResultsHistory(seeded, written, seed, results, capture)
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

// Each issue's heads share one class, at most one of the copy's own issues in twenty is left out,
// and the issue the harness wrote for the run is left out besides. A left-out head is in no event,
// no CI delivery and no result, and its commit pulls, its pull request and its check runs are
// watched; a head left to the fill gets no CI and no pull_request, merge_group or push event; a
// closed issue gets no document; and an issue holds one where the plan writes a result on it or a
// whole head of it needs a check carrying ci_check. Which issues a reader of the copy reaches is
// the case fixture's subject (TestTheHistoryPlanRefusesEachIssueAReaderReaches).
func TestTheHistoryPlanLeavesOutOnlyHeadsNeitherTheFillNorTheBackfillReaches(t *testing.T) {
	t.Parallel()
	seeded := historyFixtureSeeded(1200)
	written := historyFixtureWritten(seeded)
	plan := mustPlanWritten(t, seeded, written, 1, 120, 0)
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
	leftOut := 0
	for key := range issues {
		if classOf[key] == historyClassLeftOut {
			leftOut++
		}
	}
	if leftOut == 0 || leftOut > len(issues)/20+1 || plan.LeftOut.Issues != leftOut {
		t.Errorf("%d of the copy's %d issues are left out (the plan says %d); want some, at most one in twenty", leftOut, len(issues), plan.LeftOut.Issues)
	}
	if classOf[written.Key] != historyClassLeftOut || plan.Written == nil || plan.Written.Key != written.Key || plan.Counts.LeftOutWritten != 1 {
		t.Errorf("the written issue %s is %q and the plan holds %+v (%d written); want it left out besides the copy's own (%s)",
			written.Key, classOf[written.Key], plan.Written, plan.Counts.LeftOutWritten, plan.WrittenWhy)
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
	whole := map[string]bool{}
	for _, h := range plan.Heads {
		id := h.Repo + "#" + strconv.Itoa(h.Number)
		if h.Whole {
			whole[h.IssueKey] = true
		}
		switch {
		case h.Class != historyClassFed && ci[id]:
			t.Errorf("%s %s gets CI deliveries; want them for the fed heads alone", h.Class, id)
		case h.Class == historyClassFed && h.CheckRuns > 0 && !ci[id]:
			t.Errorf("fed %s draws %d runs and gets no CI", id, h.CheckRuns)
		case h.Class == historyClassLeftOut && (!watched[h.Repo+"@"+h.SHA] || !watched[h.Repo+"@"+strconv.Itoa(h.Number)]):
			t.Errorf("left-out %s is watched by its sha %t and its number %t; want both", id, watched[h.Repo+"@"+h.SHA], watched[h.Repo+"@"+strconv.Itoa(h.Number)])
		}
	}
	results := map[string]bool{}
	for _, r := range historyResultsOf(plan) {
		results[r.Issue] = true
		if classOf[r.Issue] == historyClassLeftOut || issues[r.Issue].facts.ClosedAt != nil {
			t.Errorf("the plan writes a %s result on %s, which is %s (facts %+v)", r.Kind, r.Issue, classOf[r.Issue], issues[r.Issue].facts)
		}
	}
	withheld, documents := 0, 0
	for _, issue := range plan.Issues {
		closed := issue.Key != written.Key && issues[issue.Key] != nil && issues[issue.Key].facts.ClosedAt != nil
		wants := issue.Key != written.Key && !closed && (results[issue.Key] || whole[issue.Key])
		if issue.Document {
			documents++
		}
		if issue.Document != wants {
			t.Errorf("%s gets a document %t; want one exactly where the plan writes a result on it (%t) or a whole head of it needs a ci_check check (%t), and it is neither closed (%t) nor the written issue",
				issue.Key, issue.Document, results[issue.Key], whole[issue.Key], closed)
		}
		if issue.Withheld {
			withheld++
			if issue.Class != historyClassLeftOut {
				t.Errorf("%s is read withheld and is %s", issue.Key, issue.Class)
			}
		}
	}
	if withheld == 0 || documents == 0 {
		t.Errorf("the plan reads %d left-out issues withheld and writes %d documents; want some of each", withheld, documents)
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
	classed := 0
	for _, h := range plan.Heads {
		if plan.SideBase == nil || h.Repo != plan.SideBase.Repo || h.Number != plan.SideBase.Number {
			classed++
		}
	}
	c := plan.Counts
	if c.SeededHeads != len(seeded.Heads) || c.WholeHeads != whole || c.Runs != runs || c.FedHeads+c.FillHeads+c.LeftOutHeads != classed ||
		c.BranchMoves != moves || c.Commits != commits || c.Issues != len(plan.Issues) || c.Watches != len(plan.Watches) {
		t.Errorf("counts %+v; want %d seeded, %d classed, %d whole with %d runs, %d moves, %d commits, %d issues, %d watches",
			c, len(seeded.Heads), classed, whole, runs, moves, commits, len(plan.Issues), len(plan.Watches))
	}
	if c.LeftOutWritten != 1 || c.LeftOutIssues <= c.LeftOutWritten {
		t.Errorf("counts %d left-out issues, %d of them written; want the copy's own and the one the harness wrote", c.LeftOutIssues, c.LeftOutWritten)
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
		historyResultStaleNo, historyResultBeforeMerge, historyResultAfterMerge, historyResultRefusedWrite,
		historyResultMoveOwn, historyResultSideOwn, historyResultLatePush} {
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
	for _, h := range plan.Heads {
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
	if plan.Counts.SeededHeads != len(seeded.Heads) || pulls != len(plan.Heads) || plan.Counts.Commits < 2*len(seeded.Heads) {
		t.Errorf("a plan of %d heads holds %d seeded heads, %d of the plan's %d heads as pull requests and %d commits",
			len(seeded.Heads), plan.Counts.SeededHeads, pulls, len(plan.Heads), plan.Counts.Commits)
	}
}

// loadgen results-history-plan writes the plan and prints each of its counts on a line of its own,
// and its -written record is the issue it leaves out besides the copy's own.
func TestTheHistoryPlansDryRunPrintsItsCounts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	seeded := historyFixtureSeeded(300)
	b, err := json.Marshal(seeded)
	if err != nil {
		t.Fatal(err)
	}
	written, err := json.Marshal(historyFixtureWritten(seeded))
	if err != nil {
		t.Fatal(err)
	}
	headsPath, planPath := filepath.Join(dir, "seeded-heads.json"), filepath.Join(dir, resultsHistoryPlanFile)
	writtenPath := filepath.Join(dir, resultsHistoryWrittenFile)
	for path, content := range map[string][]byte{headsPath: b, writtenPath: written} {
		if err := os.WriteFile(path, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := runResultsHistoryPlanTo([]string{"-heads", headsPath, "-written", writtenPath, "-out", planPath, "-results", "40", "-capture", "50"}, &out); err != nil {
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
		printed["events.push"] != plan.Counts.Events["push"] || printed["results.at_head"] != plan.Counts.Results["at_head"] ||
		printed["left_out_written"] != plan.Counts.LeftOutWritten || printed["left_out_issues"] != plan.Counts.LeftOutIssues {
		t.Errorf("the dry run printed %v; want the plan's counts %+v of %d heads", printed, plan.Counts, len(seeded.Heads))
	}
	if plan.Counts.CaptureIssues != 50 || plan.LeftOut.ReadAt != historyFixtureReadAt {
		t.Errorf("the plan captures %d issues and read its facts at %s; want the -capture 50 and the seeded heads' %s", plan.Counts.CaptureIssues, plan.LeftOut.ReadAt, historyFixtureReadAt)
	}
	if plan.Written == nil || plan.Counts.LeftOutWritten != 1 || plan.WrittenWhy != "" {
		t.Errorf("the plan holds the written issue %+v (%d, %q); want the -written record's issue left out", plan.Written, plan.Counts.LeftOutWritten, plan.WrittenWhy)
	}
	var none bytes.Buffer
	if err := runResultsHistoryPlanTo([]string{"-heads", headsPath, "-out", planPath, "-results", "40"}, &none); err != nil {
		t.Fatalf("results-history-plan with no -written: %v", err)
	}
	bare, err := readResultsHistoryPlan(planPath)
	if err != nil {
		t.Fatal(err)
	}
	if bare.Written != nil || bare.WrittenWhy == "" || bare.Counts.LeftOutWritten != 0 {
		t.Errorf("with no -written the plan holds %+v and says %q; want no written issue and the reason", bare.Written, bare.WrittenWhy)
	}
}

type historyRefusalCase struct {
	key, refusal string
	issue        seededIssue
	heads        []prHead
}

// The cases of an issue a reader of the copy reaches, each stated as the facts pr-heads reads,
// with the refusal the plan must record for it. The qualifying case is repeated, so one issue in
// twenty is one of them.
func historyRefusalCases() ([]historyRefusalCase, seededHeads) {
	repo := historyFixtureRepos[0]
	readAt := historyFixtureReadAt
	old, recent := readAt.Add(-60*24*time.Hour), readAt.Add(-5*24*time.Hour)
	checked := readAt.Add(-time.Hour)
	out := make([]historyRefusalCase, 0, 28)
	for i := range 20 {
		out = append(out, historyRefusalCase{key: "OUT-" + strconv.Itoa(i+1), refusal: "",
			issue: seededIssue{ClosedAt: &old, VerificationChecks: 1},
			heads: []prHead{{State: "merged", MergedAt: old, CheckedAt: &checked, AttributionRule: delivery.AttributionRuleVersion}}})
	}
	add := func(key, refusal string, issue seededIssue, head prHead) {
		out = append(out, historyRefusalCase{key: key, refusal: refusal, issue: issue, heads: []prHead{head}})
	}
	merged := prHead{State: "merged", MergedAt: old, CheckedAt: &checked, AttributionRule: delivery.AttributionRuleVersion}
	add("OPEN-1", "issue_open", seededIssue{VerificationChecks: 1}, merged)
	add("RECENT-1", "closed_recently_holding_a_merged_pull_request", seededIssue{ClosedAt: &recent, VerificationChecks: 1}, merged)
	add("LINKED-1", "explicit_links", seededIssue{ClosedAt: &old, VerificationChecks: 1, ExternalLinks: 1}, merged)
	add("NOCHECK-1", "no_verification_check", seededIssue{ClosedAt: &old}, merged)
	add("FRESH-1", "head_open_or_merged_recently", seededIssue{ClosedAt: &old, VerificationChecks: 1},
		prHead{State: "merged", MergedAt: recent, CheckedAt: &checked, AttributionRule: delivery.AttributionRuleVersion})
	add("UNREAD-1", "head_checked_at_null", seededIssue{ClosedAt: &old, VerificationChecks: 1},
		prHead{State: "merged", MergedAt: old, AttributionRule: delivery.AttributionRuleVersion})
	add("OLDRULE-1", "head_attribution_rule_below_the_build", seededIssue{ClosedAt: &old, VerificationChecks: 1},
		prHead{State: "merged", MergedAt: old, CheckedAt: &checked, AttributionRule: delivery.AttributionRuleVersion - 1})
	add("NAMED-1", "head_commits_named_elsewhere", seededIssue{ClosedAt: &old, VerificationChecks: 1},
		prHead{State: "merged", MergedAt: old, CheckedAt: &checked, AttributionRule: delivery.AttributionRuleVersion, NamedBy: []string{"OTHER-1"}})
	seeded := seededHeads{Multiple: 1, ReadAt: readAt}
	number := 100
	for i := range out {
		c := &out[i]
		c.issue.Key = c.key
		seeded.Issues = append(seeded.Issues, c.issue)
		for j := range c.heads {
			number++
			h := c.heads[j]
			h.Repo, h.Number, h.IssueKey = repo, number, c.key
			h.SHA, h.BaseRef, h.Title = fmt.Sprintf("%040x", 0x5e0000+number), historyDefaultBranch, c.key+": a change"
			h.MergeCommit = fmt.Sprintf("%040x", 0x5f0000+number)
			c.heads[j] = h
			seeded.Heads = append(seeded.Heads, h)
		}
	}
	return out, seeded
}

// An issue is left out only where no reader of the copy reaches it: the history fill, the CI
// backfill and the delivery reconcile each have their case, as has an issue whose head commits
// another issue's result names, and the plan records each refusal by name.
func TestTheHistoryPlanRefusesEachIssueAReaderReaches(t *testing.T) {
	t.Parallel()
	cases, seeded := historyRefusalCases()
	plan := mustPlanSeeded(t, seeded, 1, 20, 0)
	classOf := map[string]string{}
	for _, h := range plan.Heads {
		classOf[h.IssueKey] = h.Class
	}
	refusals := map[string]bool{}
	qualified := 0
	for _, c := range cases {
		if c.refusal == "" {
			qualified++
			continue
		}
		refusals[c.refusal] = true
		if classOf[c.key] == historyClassLeftOut {
			t.Errorf("%s is left out, and %s: %+v, heads %+v", c.key, c.refusal, c.issue, c.heads)
		}
	}
	if plan.LeftOut.Eligible != qualified || plan.LeftOut.Issues == 0 || plan.LeftOut.Issues > (len(cases)+10)/20 {
		t.Errorf("%d of the %d issues qualify and the plan leaves out %d of %d eligible; want %d eligible and one in twenty left out",
			qualified, len(cases), plan.LeftOut.Issues, plan.LeftOut.Eligible, qualified)
	}
	for refusal := range refusals {
		if plan.LeftOut.Refused[refusal] == 0 {
			t.Errorf("the plan records the refusals %v; want %s among them", plan.LeftOut.Refused, refusal)
		}
	}
	for refusal := range plan.LeftOut.Refused {
		if !refusals[refusal] {
			t.Errorf("the plan refuses an issue for %s, which no case holds: %v", refusal, plan.LeftOut.Refused)
		}
	}
}

// The written issue's head and merge are in the history, with a commit after the merge, so no fed
// push or merge names the merge as the commit before it; no event, CI delivery or result names
// the issue, and its commit pulls, pull request and check runs are watched.
func TestThePlanPlacesTheWrittenIssuesMergeWithAFillerAfterIt(t *testing.T) {
	t.Parallel()
	seeded := historyFixtureSeeded(600)
	written := historyFixtureWritten(seeded)
	plan := mustPlanWritten(t, seeded, written, 1, 60, 0)
	if plan.Written == nil {
		t.Fatalf("the plan leaves out no written issue: %s", plan.WrittenWhy)
	}
	w := *plan.Written
	d := historyDAGs(t, plan)[w.Repo]
	if w.MergeCommit == "" || w.Filler == "" || len(w.Commits) == 0 {
		t.Fatalf("the plan's written issue is %+v; want its commits, its merge and the filler after it", w)
	}
	if parents := d.parents[w.Filler]; len(parents) != 1 || parents[0] != w.MergeCommit {
		t.Errorf("the filler %s has the parents %v; want the merge %s alone", w.Filler, parents, w.MergeCommit)
	}
	if parents := d.parents[w.MergeCommit]; len(parents) != 2 || parents[1] != w.SHA {
		t.Errorf("the written merge %s has the parents %v; want a base and the head %s", w.MergeCommit, parents, w.SHA)
	}
	named := map[string]bool{w.SHA: true, w.MergeCommit: true}
	for _, e := range slices.Concat(plan.Prewindow.Events, historyWindowEvents(plan)) {
		if e.Repo != w.Repo {
			continue
		}
		for _, sha := range slices.Concat(e.Commits, []string{e.Before, e.After, e.HeadSHA, e.BaseSHA, e.MergeCommit}) {
			if named[sha] {
				t.Errorf("the %s event %+v names the written issue's commit %s", e.Kind, e, sha)
			}
		}
		if e.Number == w.Number {
			t.Errorf("the %s event names the written issue's pull request #%d", e.Kind, w.Number)
		}
	}
	for _, r := range historyResultsOf(plan) {
		if r.Issue == w.Key {
			t.Errorf("the plan writes a %s result on the written issue %s", r.Kind, w.Key)
		}
	}
	for _, head := range plan.Prewindow.CIHeads {
		if head.SHA == w.SHA {
			t.Errorf("the written issue's head %s gets CI", w.SHA)
		}
	}
	classes := map[string]bool{}
	for _, rule := range plan.Watches {
		if rule.Repository == w.Repo && (slices.Contains(rule.Names, w.SHA) || slices.Contains(rule.Names, strconv.Itoa(w.Number))) {
			classes[rule.Class] = true
		}
	}
	for _, class := range []string{historyCommitPullsClass, historyPullClass, historyCheckRunsClass} {
		if !classes[class] {
			t.Errorf("the written issue's head is watched on %v; want %s among them", classes, class)
		}
	}
	for _, issue := range plan.Issues {
		if issue.Key == w.Key && (!issue.Written || !issue.Withheld || issue.Document) {
			t.Errorf("the written issue is planned as %+v; want it written, read withheld and given no document", issue)
		}
	}
}

func historyWindowEvents(plan resultsHistoryPlan) []historyEvent {
	var events []historyEvent
	for _, s := range plan.Window {
		events = append(events, s.Events...)
	}
	return events
}

// A base that is not the default one is moved only where a result sits at a commit that move
// brings; where no seeded base qualifies, the plan adds a side branch of its own with a pull
// request above every seeded number, merged into it in the history, on a fed open issue, and
// every base it does not move is listed with the reason.
func TestThePlanMovesASideBaseOnlyWhereAResultCanSitOnIt(t *testing.T) {
	t.Parallel()
	for _, bases := range []bool{true, false} {
		seeded := historyFixtureSeeded(600)
		if !bases {
			for i := range seeded.Heads {
				seeded.Heads[i].BaseRef = historyDefaultBranch
			}
		}
		plan := mustPlanSeeded(t, seeded, 1, 60, 0)
		moved := map[string]bool{}
		for _, s := range plan.Window {
			if s.Kind == historyStepBasePush {
				moved[s.Move.Repository+"@"+s.Move.Branch] = true
				if s.Move.Branch == historyDefaultBranch || s.Own == nil || len(s.Issues) == 0 {
					t.Errorf("the side move %+v carries the own result %+v and the issues %v; want a non-default base with a result of its own", s.Move, s.Own, s.Issues)
				}
			}
		}
		if len(moved) == 0 {
			t.Errorf("seeded side bases %t: the plan moves no side base", bases)
		}
		for _, base := range plan.SideBasesNotMoved {
			if moved[base.Repo+"@"+base.Base] || base.Reason == "" {
				t.Errorf("the plan lists %s's %s as not moved (%q) and moves it %t", base.Repo, base.Base, base.Reason, moved[base.Repo+"@"+base.Base])
			}
		}
		if bases && plan.SideBase == nil {
			continue
		}
		if plan.SideBase == nil {
			t.Fatal("no seeded base is a side base and the plan adds none")
		}
		side := *plan.SideBase
		if side.Base != historySideBranch || side.Issue == "" || !moved[side.Repo+"@"+side.Base] {
			t.Errorf("the synthetic side base is %+v; want %s moved, on a fed issue", side, historySideBranch)
		}
		largest, pull := 0, false
		for _, h := range seeded.Heads {
			if h.Repo == side.Repo {
				largest = max(largest, h.Number)
			}
		}
		for _, r := range plan.History.Repositories {
			if r.Repository != side.Repo {
				continue
			}
			for _, p := range r.Pulls {
				if p.Number == side.Number {
					pull = p.BaseRef == historySideBranch && p.State == "merged" && strings.Contains(p.Title, side.Issue)
				}
			}
		}
		if side.Number <= largest || !pull {
			t.Errorf("the synthetic pull request is #%d of %d seeded, merged into %s on %s: %t", side.Number, largest, historySideBranch, side.Issue, pull)
		}
	}
}

// The window leaves at least a quarter of an hour between the stale push and the next move of the
// default branch, so a stale result has time to be restored before the branch moves again.
func TestTheWindowLeavesAQuarterHourAfterTheStalePush(t *testing.T) {
	t.Parallel()
	plan := mustPlanSeeded(t, historyFixtureSeeded(1500), 1, 120, 0)
	const hour = float64(time.Hour)
	var stale float64
	next := 1.0
	for _, s := range plan.Window {
		if s.Kind == historyStepStaleOpen {
			stale = s.At
		}
		if stale > 0 && s.At > stale && s.Move != nil && s.Move.Branch == historyDefaultBranch && s.Kind != historyStepBasePush && s.At < next {
			next = s.At
		}
	}
	if stale == 0 {
		t.Fatal("the window holds no stale probe")
	}
	if gap := time.Duration((next - stale) * hour); gap < 15*time.Minute {
		t.Errorf("the window moves the default branch again %s after the stale push (at %g, then %g); want at least 15 minutes of an hour's window", gap, stale, next)
	}
}

// Every whole head is a CI subject of its issue and the check of its Verification document that
// carries ci_check, or is excluded with the reason, so the judge's expected subjects come from
// the plan and a correct build can pass.
func TestEveryWholeHeadIsACISubjectOrIsExcludedWithItsReason(t *testing.T) {
	t.Parallel()
	plan := mustPlanSeeded(t, historyFixtureSeeded(1200), 1, 120, 0)
	subjects := map[string]historyCISubject{}
	for _, s := range plan.CISubjects {
		subjects[s.Repo+"@"+s.SHA] = s
	}
	excluded := map[string]string{}
	for _, e := range plan.CISubjectsExcluded {
		excluded[e.Repo+"@"+e.SHA] = e.Reason
	}
	documents := map[string]bool{}
	for _, issue := range plan.Issues {
		documents[issue.Key] = issue.Document && issue.CI
	}
	whole := 0
	for _, h := range plan.Heads {
		id := h.Repo + "@" + h.SHA
		if !h.Whole {
			if _, held := subjects[id]; held {
				t.Errorf("%s#%d is no whole head and is a CI subject", h.Repo, h.Number)
			}
			continue
		}
		whole++
		subject, held := subjects[id]
		switch {
		case held && (subject.Issue != h.IssueKey || subject.Check != plan.Checks.CI || !documents[h.IssueKey]):
			t.Errorf("the CI subject of %s#%d is %+v; want its issue %s, the check %s of the document it gets", h.Repo, h.Number, subject, h.IssueKey, plan.Checks.CI)
		case !held && excluded[id] == "":
			t.Errorf("the whole head %s#%d of %q is neither a CI subject nor excluded with a reason", h.Repo, h.Number, h.IssueKey)
		}
	}
	if whole == 0 || len(plan.CISubjects) == 0 {
		t.Errorf("the plan holds %d whole heads and %d CI subjects; want some of each", whole, len(plan.CISubjects))
	}
}
