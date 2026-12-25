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

func historyFixtureHeads(n int) []prHead {
	numbers := map[string]int{}
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	heads := make([]prHead, 0, n)
	for i := range n {
		k := i * 4 / 5
		repo := historyFixtureRepos[k%2]
		numbers[repo]++
		h := prHead{Repo: repo, Number: 100 + numbers[repo], SHA: fmt.Sprintf("%040x", 0xabc000000+i), State: "open",
			IssueKey: "FIX-" + strconv.Itoa(k+1), BaseRef: "main", HeadRef: "fix-" + strconv.Itoa(i), Title: "Fix " + strconv.Itoa(k+1), CheckRuns: i % 4}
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
		h.IssueClosed = h.IssueKey != "" && k%6 == 0
		heads = append(heads, h)
	}
	return heads
}

func mustPlanHistory(t *testing.T, heads []prHead, seed uint64, results, capture int) resultsHistoryPlan {
	t.Helper()
	plan, err := planResultsHistory(heads, seed, results, capture)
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
	seen := map[string]bool{}
	queue := []string{tip}
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if c == sha {
			return true
		}
		if seen[c] {
			continue
		}
		seen[c] = true
		queue = append(queue, d.parents[c]...)
	}
	return false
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

// The plan is a pure function of the seeded heads and the seed: two plans of the same heads, in any
// order, are the same bytes, and another seed classes the issues anew.
func TestTheHistoryPlanIsAPureFunctionOfTheHeadsAndTheSeed(t *testing.T) {
	t.Parallel()
	heads := historyFixtureHeads(600)
	shuffled := slices.Clone(heads)
	rand.New(rand.NewPCG(3, 4)).Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	first, err := json.Marshal(mustPlanHistory(t, heads, 1, 120, 400))
	if err != nil {
		t.Fatal(err)
	}
	again, err := json.Marshal(mustPlanHistory(t, shuffled, 1, 120, 400))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, again) {
		t.Error("two plans of the same heads and seed differ")
	}
	one, other := mustPlanHistory(t, heads, 1, 120, 400), mustPlanHistory(t, heads, 2, 120, 400)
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

// Each issue's heads share one class; about one issue in twenty is left out and two in twenty are
// left to the fill; a left-out head is in no event, no CI delivery and no result, and is watched on
// each of its facts; a head left to the fill gets CI and no pull_request, merge_group or push event;
// and no closed issue gets a document or a result.
func TestTheHistoryPlanClassesIssuesAndKeepsEachClassToItsFeed(t *testing.T) {
	t.Parallel()
	heads := historyFixtureHeads(1200)
	plan := mustPlanHistory(t, heads, 1, 120, 400)
	classOf := map[string]string{}
	byKey := map[string]int{}
	for _, h := range plan.Heads {
		key := historyKeyOf(prHead{Repo: h.Repo, Number: h.Number, IssueKey: h.IssueKey})
		if class, ok := classOf[key]; ok && class != h.Class {
			t.Errorf("the heads of %s are classed %s and %s; want one class for an issue", key, class, h.Class)
		}
		classOf[key] = h.Class
	}
	for _, class := range classOf {
		byKey[class]++
	}
	keys := float64(len(classOf))
	if share := float64(byKey[historyClassLeftOut]) / keys; share < 0.02 || share > 0.09 {
		t.Errorf("%d of %d issues are left out (%.3f); want about 1 in 20", byKey[historyClassLeftOut], len(classOf), share)
	}
	if share := float64(byKey[historyClassFill]) / keys; share < 0.05 || share > 0.16 {
		t.Errorf("%d of %d issues are left to the fill (%.3f); want about 2 in 20", byKey[historyClassFill], len(classOf), share)
	}
	class := map[string]string{}
	headOf := map[string]string{}
	closed := map[string]bool{}
	for _, h := range heads {
		closed[h.IssueKey] = h.IssueClosed
	}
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
	watched := map[string]int{}
	for _, rule := range plan.Watches {
		for _, name := range rule.Names {
			watched[rule.Repository+"@"+name]++
		}
	}
	for _, h := range plan.Heads {
		id := h.Repo + "#" + strconv.Itoa(h.Number)
		switch {
		case h.Class == historyClassLeftOut && ci[id]:
			t.Errorf("left-out %s gets CI deliveries", id)
		case h.Class != historyClassLeftOut && h.CheckRuns > 0 && !ci[id]:
			t.Errorf("%s %s draws %d runs and gets no CI", h.Class, id, h.CheckRuns)
		case h.Class == historyClassLeftOut && watched[h.Repo+"@"+h.SHA] != 3:
			t.Errorf("left-out %s's head is named by %d watches; want its comparisons, its pull requests and its check runs", id, watched[h.Repo+"@"+h.SHA])
		}
	}
	for _, r := range historyResultsOf(plan) {
		if classOf[r.Issue] == historyClassLeftOut || closed[r.Issue] {
			t.Errorf("the plan writes a %s result on %s, which is %s (closed %t)", r.Kind, r.Issue, classOf[r.Issue], closed[r.Issue])
		}
	}
	for _, issue := range plan.Issues {
		if closed[issue.Key] {
			t.Errorf("the plan writes the document of the closed issue %s", issue.Key)
		}
	}
	withheld := 0
	for _, issue := range plan.Issues {
		if issue.Class == historyClassLeftOut && issue.Capture {
			withheld++
		}
	}
	if withheld == 0 {
		t.Error("no left-out issue is captured; want at least one withheld read")
	}
}

// The plan's counts are what it holds: the seeded heads, the whole heads and their runs, each
// event and result by kind, the moves, the issues and the commits.
func TestTheHistoryPlanCountsWhatItHolds(t *testing.T) {
	t.Parallel()
	heads := historyFixtureHeads(600)
	plan := mustPlanHistory(t, heads, 1, 120, 400)
	c := plan.Counts
	whole, runs := 0, 0
	for _, h := range heads {
		if class := historyClassOf(historyKeyOf(h), 1); class != historyClassLeftOut && h.CheckRuns > 0 {
			whole++
			runs += h.CheckRuns
		}
	}
	events := map[string]int{"check_run": runs, "check_suite": whole, "workflow_run": whole}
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
	if c.SeededHeads != len(heads) || c.WholeHeads != whole || c.Runs != runs || c.FedHeads+c.FillHeads+c.LeftOutHeads != len(heads) ||
		c.BranchMoves != moves || c.Commits != commits || c.Issues != len(plan.Issues) || c.Watches != len(plan.Watches) {
		t.Errorf("counts %+v; want %d seeded, %d whole with %d runs, %d moves, %d commits, %d issues, %d watches",
			c, len(heads), whole, runs, moves, commits, len(plan.Issues), len(plan.Watches))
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
	if c.LatePushes != 1 || c.CompleteIssues == 0 || c.MovedIssues == 0 {
		t.Errorf("counts %d late pushes, %d complete and %d moved issues; want 1 late push and some of each", c.LatePushes, c.CompleteIssues, c.MovedIssues)
	}
}

// The history is one DAG each read and event agrees with: each commit after its parents, each
// pull request's commits in it with its head last at the seeded sha, each merge commit's parents
// the base before it and the head, each branch at one of its commits; each result's commit in it,
// where its kind says (at the open head, holding the merge or lacking it); the follow-ups off the
// default branch until the window's push carries them; a forced push that drops one commit no
// result names; the stale commit on the forced tip; and the late pushes fed in reverse order.
func TestTheHistoryPlansHistoryIsOneDAG(t *testing.T) {
	t.Parallel()
	heads := historyFixtureHeads(600)
	plan := mustPlanHistory(t, heads, 1, 120, 400)
	dags := historyDAGs(t, plan)
	headSHA := map[string]string{}
	for _, h := range heads {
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
	var tips []string
	var forcedFrom, forced string
	var lateFirst, lateSecond *historyStep
	for i := range plan.Window {
		s := &plan.Window[i]
		if i > 0 && s.At < plan.Window[i-1].At || s.At <= 0 || s.At >= 1 {
			t.Errorf("step %d (%s) is at %g; want steps in order inside the window", i, s.Kind, s.At)
		}
		if s.Move == nil || s.Move.Branch != historyDefaultBranch || s.Kind == historyStepBasePush {
			continue
		}
		window = s.Move.Repository
		switch s.Kind {
		case historyStepForced:
			forcedFrom, forced = tips[len(tips)-1], s.Move.Tip
			if s.Rule == nil || !slices.Contains(s.Rule.Names, s.Move.Tip) || s.Rule.Times != 1 || s.Rule.Status == 0 {
				t.Errorf("the forced push arms %+v; want a rule that refuses once a comparison naming its tip %s", s.Rule, s.Move.Tip)
			}
		case historyStepLatePush:
			if lateFirst == nil {
				lateFirst = s
			} else {
				lateSecond = s
			}
		}
		tips = append(tips, s.Move.Tip)
	}
	d := dags[window]
	mainTold := d.repo.Branches[historyDefaultBranch]
	var mainPush *historyStep
	for i := range plan.Window {
		if plan.Window[i].Kind == historyStepPush {
			mainPush = &plan.Window[i]
		}
	}
	if mainPush == nil || forced == "" || lateFirst == nil || lateSecond == nil {
		t.Fatalf("the window holds no main push, forced push or two late pushes: %+v", plan.Window)
	}
	for _, sha := range mainPush.Events[0].Commits {
		if d.reaches(mainTold, sha) || !d.reaches(mainPush.Move.Tip, sha) {
			t.Errorf("follow-up %s: on main as told %t, under the push's tip %t; want it off main until the push carries it", sha, d.reaches(mainTold, sha), d.reaches(mainPush.Move.Tip, sha))
		}
	}
	dropped := []string{}
	kept := d.ancestry(forced)
	for sha := range d.ancestry(forcedFrom) {
		if !kept[sha] {
			dropped = append(dropped, sha)
		}
	}
	results := historyResultsOf(plan)
	if len(dropped) != 1 {
		t.Errorf("the forced push from %s to %s drops %v; want one commit", forcedFrom, forced, dropped)
	}
	for _, r := range results {
		if slices.Contains(dropped, r.Commit) {
			t.Errorf("the forced push drops %s, at which the %s result on %s is written", r.Commit, r.Kind, r.Issue)
		}
	}
	if len(lateSecond.Events) != 2 || lateSecond.Events[0].After != lateSecond.Move.Tip || lateSecond.Events[1].After != lateFirst.Move.Tip ||
		lateSecond.Events[1].Before != forced || d.parents[lateSecond.Move.Tip][0] != lateFirst.Move.Tip {
		t.Errorf("the late pushes are %+v then %+v; want the move to L1, then the move to L2 feeding L2's push before L1's", lateFirst, lateSecond)
	}
	for _, r := range results {
		rd := dags[r.Repo]
		if _, ok := rd.position[r.Commit]; !ok {
			t.Errorf("the %s result on %s is at %s, which %s's history does not hold", r.Kind, r.Issue, r.Commit, r.Repo)
			continue
		}
		merge := merges[r.Repo+"#"+strconv.Itoa(r.Number)]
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
			if !slices.Contains(mainPush.Events[0].Commits, r.Commit) {
				t.Errorf("the off-branch result on %s is at %s, which the main push does not carry", r.Issue, r.Commit)
			}
		case historyResultStaleNo:
			if d.parents[r.Commit][0] != forced || d.reaches(forced, r.Commit) {
				t.Errorf("the stale result on %s is at %s with the parents %v; want a commit on the forced tip %s", r.Issue, r.Commit, d.parents[r.Commit], forced)
			}
		}
		if r.Kind == historyResultRefusedWrite && (r.Refuse == nil || !slices.Contains(r.Refuse.Names, r.Commit) || !slices.Contains(r.Refuse.Names, merge) || r.Refuse.Times != 1) {
			t.Errorf("the refused write arms %+v; want a rule that refuses once the comparison of %s and %s", r.Refuse, r.Commit, merge)
		}
	}
}

// A plan of thirty thousand heads holds each of them, in a history of every pull request's commits.
func TestTheHistoryPlanHoldsTensOfThousandsOfHeads(t *testing.T) {
	t.Parallel()
	heads := historyFixtureHeads(30000)
	plan := mustPlanHistory(t, heads, 1, 120, 400)
	pulls := 0
	for _, r := range plan.History.Repositories {
		pulls += len(r.Pulls)
	}
	if plan.Counts.SeededHeads != len(heads) || pulls != len(heads) || plan.Counts.Commits < 2*len(heads) {
		t.Errorf("a plan of %d heads holds %d seeded heads, %d pull requests and %d commits", len(heads), plan.Counts.SeededHeads, pulls, plan.Counts.Commits)
	}
}

// loadgen results-history-plan writes the plan and prints each of its counts on a line of its own.
func TestTheHistoryPlansDryRunPrintsItsCounts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	heads := historyFixtureHeads(300)
	b, err := json.Marshal(seededHeads{Multiple: 1, Heads: heads})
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
	if printed["seeded_heads"] != len(heads) || printed["whole_heads"] != plan.Counts.WholeHeads || printed["capture_issues"] != plan.Counts.CaptureIssues ||
		printed["events.push"] != plan.Counts.Events["push"] || printed["results.at_head"] != plan.Counts.Results["at_head"] {
		t.Errorf("the dry run printed %v; want the plan's counts %+v of %d heads", printed, plan.Counts, len(heads))
	}
	if plan.Counts.CaptureIssues > 50 {
		t.Errorf("the plan captures %d issues; want at most the -capture 50", plan.Counts.CaptureIssues)
	}
}
