package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

func historySHA(n int) string { return fmt.Sprintf("%040x", n) }

var (
	histF1    = historySHA(1)
	histMerge = historySHA(2)
	histWhole = historySHA(3)
	histStale = historySHA(4)
	histRefus = historySHA(5)
	histLeft  = historySHA(6)
	histTip   = historySHA(7)
	histAt    = time.Date(2026, 12, 1, 12, 10, 0, 0, time.UTC)
)

func histAfter(id, commit, answer, reason string) historyCheck {
	return historyCheck{BlockID: "after", ComparedWith: []historyBasis{{Kind: "branch", Branch: "main", MergeCommit: histMerge}}, PassAnswer: "yes",
		Results: []historyStanding{{ID: id, Commit: commit, Answer: answer, Reason: reason}}}
}

func histCI(state string) historyCheck {
	return historyCheck{BlockID: "ci", ComparedWith: []historyBasis{{Kind: "pull_request", Commit: histWhole}}, PassAnswer: "yes",
		Subjects: []historySubject{{Basis: historyBasis{Kind: "pull_request", Commit: histWhole}, Answer: "yes", CIState: state}}}
}

func histChecks(issue, fedAnswer string) []historyCheck {
	switch issue {
	case "FED-1":
		return []historyCheck{histAfter("r-fed", histF1, fedAnswer, ""), histCI("pass")}
	case "FILL-1":
		return []historyCheck{histAfter("r-fill", histF1, "at_basis", "")}
	case "LEFT-1":
		return []historyCheck{{BlockID: "after", ComparedWith: []historyBasis{}, PassAnswer: "unknown", PassReason: "not_recorded"}}
	case "STALE-1":
		return []historyCheck{histAfter("r-stale", histStale, "other_commit", "")}
	}
	return []historyCheck{histAfter("r-ref", histRefus, "at_basis", "")}
}

var histIssues = []historyIssue{
	{Key: "FED-1", Class: historyClassFed, Repo: "acme/widgets", Complete: true, Capture: true},
	{Key: "FILL-1", Class: historyClassFill, Repo: "acme/widgets", Capture: true},
	{Key: "LEFT-1", Class: historyClassLeftOut, Repo: "acme/widgets", Withheld: true, Capture: true},
	{Key: "STALE-1", Class: historyClassFed, Repo: "acme/widgets", Stale: true, Capture: true},
	{Key: "REF-1", Class: historyClassFed, Repo: "acme/widgets", Capture: true},
}

var histUnreadHomes = []string{"commit_holds_unread", "branch_commit_reads", "repository_default_branches", "commit_pull_coverage", "pull_request_merge_unread"}

func histCapture(label, fedAnswer string) historyAnswers {
	a := historyAnswers{Schema: 1, Label: label, At: histAt}
	var id int64
	for _, issue := range histIssues {
		ia := historyIssueAnswers{Key: issue.Key, Class: issue.Class, Routes: map[string]historyRouteAnswer{}}
		for _, route := range []string{historyRouteV1, historyRouteV2} {
			id++
			ia.Routes[route] = historyRouteAnswer{Status: 200, Checks: histChecks(issue.Key, fedAnswer)}
			a.Reads = append(a.Reads, historyRead{ID: id, Class: historyReadCapture, Route: route, Issue: issue.Key, Status: 200,
				Fake:     map[string]int{githubfake.DependencyCI: 0, githubfake.DependencyFixedComparison: 0},
				Baseline: map[string]int{githubfake.DependencyCI: 0, githubfake.DependencyFixedComparison: 0}})
		}
		a.Issues = append(a.Issues, ia)
	}
	return a
}

func histStaleAnswer(answer, reason string) *historyRouteAnswer {
	return &historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-stale", histStale, answer, reason)}}
}

func histUnreadFacts(label string, named map[string][]string) *historyUnreadRecord {
	rec := &historyUnreadRecord{Label: label, FailedBy: map[string][]string{}}
	for _, home := range histUnreadHomes {
		rec.FailedBy[home] = append([]string{}, named[home]...)
	}
	return rec
}

func goodHistory() *resultsHistoryInput {
	h := &resultsHistoryInput{
		Counts: historyPlanCounts{SeededHeads: 6, WholeHeads: 4, Runs: 9, Events: map[string]int{"pull_request": 3, "push": 2},
			FillHeads: 1, LeftOutHeads: 1, BranchMoves: 1, LatePushes: 1},
		Issues:   slices.Clone(histIssues),
		LeftOut:  historyLeftOut{Rule: "heads merged over 30 days ago or closed unmerged, on closed issues with no explicit link", Issues: 1, Eligible: 2},
		Withheld: map[string][]string{"LEFT-1": {histLeft}},
		Whole:    []string{histWhole},
		Watches:  []string{"watch-left"},
		Refusals: []string{"refuse-forced", "refuse-write"},
		Carried:  []historyResult{{Issue: "FED-1", Commit: histF1, Kind: historyResultOffBranch, Carried: histTip}},
		Stale:    []historyResult{{Issue: "STALE-1", Commit: histStale, Kind: historyResultStaleNo}},
		StaleTip: historyStaleTip{Repo: "acme/widgets", Branch: "main", Tip: histTip, StoredAt: histAt.Add(-time.Second)},
		Feed: &historyFeedRecord{Deliveries: map[string]historySent{"pull_request": {Sent: 3, Answered: map[string]int{"202": 3}}},
			Results: []historyWrite{
				{Result: historyResult{Issue: "FED-1", Commit: histF1, Kind: historyResultOffBranch, Carried: histTip}, Recorded: true, Tries: []historyTry{{Status: 201}}},
				{Result: historyResult{Issue: "FILL-1", Commit: histF1, Kind: historyResultHoldsMerge}, Recorded: true, Tries: []historyTry{{Status: 201}}},
			}},
		Window: &historyWindowRecord{
			Steps: []historyStepRun{
				{Kind: historyStepPush, Repo: "acme/widgets", Branch: "main", Tip: histTip, PushedAt: histAt.Add(-2 * time.Second), StoredAt: histAt.Add(-time.Second)},
				{Kind: historyStepLatePush},
			},
			Results: []historyWrite{{Result: historyResult{Issue: "REF-1", Commit: histRefus, Kind: historyResultRefusedWrite, Refuse: &githubfake.Rule{ID: "refuse-write"}},
				Recorded: true, Tries: []historyTry{{Status: 503, Code: "GITHUB_UNREADABLE", RetryAfter: "5"}, {Status: 201}}}},
			Reads: []historyRead{
				{ID: 1, Class: historyReadComplete, Route: historyRouteV1, Issue: "FED-1", At: histAt, Status: 200},
				{ID: 2, Class: historyReadComplete, Route: historyRouteV2, Issue: "FED-1", At: histAt, Status: 200},
				{ID: 3, Class: historyReadStale, Route: historyRouteV1, Issue: "STALE-1", At: histAt, Status: 200, NotKnown: 1, Answer: histStaleAnswer("unknown", "not_recorded")},
				{ID: 4, Class: historyReadStale, Route: historyRouteV2, Issue: "STALE-1", At: histAt.Add(5 * time.Second), Status: 200, NotKnown: 1, Answer: histStaleAnswer("unknown", "not_recorded")},
				{ID: 5, Class: historyReadStale, Route: historyRouteV1, Issue: "STALE-1", At: histAt.Add(10 * time.Second), Status: 200, Answer: histStaleAnswer("other_commit", "")},
				{ID: 6, Class: historyReadWithheld, Route: historyRouteV1, Issue: "LEFT-1", At: histAt, Status: 200, NotKnown: 1,
					Answer: &historyRouteAnswer{Status: 200, Checks: histChecks("LEFT-1", "")}, Rules: map[string]int{"watch-left": 0}},
			},
			Rules: map[string]githubfake.RuleCounts{"refuse-forced": {Matched: 2, Refused: 1}, "refuse-write": {Matched: 2, Refused: 1}, "watch-left": {}},
			Moves: []githubfake.MoveRecord{{Repository: "acme/widgets", Branch: "main", Tip: histTip, At: histAt.Add(-2 * time.Second)}},
		},
		Fill: &historyFill{Placement: "before-window", Started: histAt.Add(-20 * time.Minute), Ended: histAt.Add(-5 * time.Minute), Exit: new(0), LastLine: "results-fill: filled 2 heads"},
		Answers: map[string]historyAnswers{
			historyCaptureBefore: histCapture(historyCaptureBefore, "other_commit"),
			historyCaptureHead:   histCapture(historyCaptureHead, "at_basis"),
			historyCaptureMain:   histCapture(historyCaptureMain, "at_basis"),
		},
		Facts:  histUnreadFacts(historyCaptureHead, map[string][]string{"commit_holds_unread": {"log-elsewhere"}}),
		Access: historyAccess{Files: []string{"final-metrics-a.log"}, Reads: map[string]historyAccessLine{}, Get: historyGetSends{Lines: 20}, Writes: historyWriteSends{Lines: 3, Calls: 4}},
		Moves:  historyMovesFacts{Examined: 6},
	}
	for _, id := range []int64{3, 4, 5} {
		h.Tips = append(h.Tips, historyTipFact{Class: historyReadStale, Read: id, Result: "r-stale", Branch: "main", Tip: histTip})
	}
	for _, label := range []string{historyCaptureBefore, historyCaptureHead} {
		for _, r := range h.Answers[label].Reads {
			h.Access.Reads[historyUserAgent(historyCaptureClass(label), r.ID)] = historyAccessLine{Route: r.Route, Status: 200, GitHubCalls: new(int64(0))}
		}
	}
	for _, r := range h.Window.Reads {
		line := historyAccessLine{Status: 200, GitHubCalls: new(int64(0))}
		if r.Class == historyReadWithheld {
			line.LogID, line.Caused, line.CauseCommits = "log-w", true, []string{histLeft}
		}
		h.Access.Reads[historyUserAgent(r.Class, r.ID)] = line
	}
	return h
}

func goodHistoryDelta() map[string]float64 {
	delta := map[string]float64{}
	httpObs(delta, "GET", resultsV1, "2xx", slices.Repeat([]float64{0.05}, 100)...)
	httpObs(delta, "GET", resultsV2, "2xx", slices.Repeat([]float64{0.05}, 100)...)
	for caller, n := range map[string]float64{"api": 4, "webhook_intake": 7, "results": 2, "results_history_fill": 3, "results_repair": 1} {
		githubRequests(delta, caller, n)
	}
	return delta
}

func historyMeasuresOf(h *resultsHistoryInput) []measure {
	return runJudgeMeasures(judgeInput{Window: windowSeries{Delta: goodHistoryDelta()}, ResultsHistory: h})
}

func wantHistoryState(t *testing.T, ms []measure, id string, want measureState, about string) measure {
	t.Helper()
	m := measureByID(t, ms, id)
	if m.State != want || !m.Gated {
		t.Errorf("%s: %s is %s (gated %t, value %v, reason %q), want a gated %s", about, id, m.State, m.Gated, m.Value, m.Reason, want)
	}
	return m
}

func TestEveryResultsLinePassesOnAGoodRun(t *testing.T) {
	t.Parallel()
	gated := 0
	for _, m := range historyMeasuresOf(goodHistory()) {
		if !m.Gated || !strings.HasPrefix(m.ID, "results.") {
			continue
		}
		gated++
		if m.State != measurePass {
			t.Errorf("a good run: %s is %s (%v, %q), want a pass", m.ID, m.State, m.Value, m.Reason)
		}
	}
	if gated == 0 {
		t.Fatal("a good run holds no gated results line")
	}
}

// The counts come from the run's records: the feed's 2 recorded writes and the refused write the
// window recorded on retry, all on fed and filled issues; the one result the plan put on a
// commit a window move carries, other_commit before and at_basis after; each refusal rule's one
// refusal and its retry; the result writes' github_calls; and the window's requests by caller.
func TestTheResultsHistoryCountsComeFromTheRecords(t *testing.T) {
	t.Parallel()
	ms := historyMeasuresOf(goodHistory())
	for id, want := range map[string]float64{
		"results.history.seeded_heads": 6, "results.history.whole_heads": 4, "results.history.runs": 9, "results.history.events": 5,
		"results.history.fill_heads": 1, "results.history.left_out_heads": 1, "results.history.branch_moves": 1, "results.history.late_pushes": 1,
		"results.history.results_recorded": 3, "results.history.results_on_fed_and_filled": 3, "results.history.nos_before_moves": 1,
		"results.history.answers_moves_changed": 1, "results.history.refused_reads": 2, "results.history.refused_retries": 2,
		"results.sends.result_writes": 4, "results.sends.intake": 7, "results.sends.get_comparisons": 2, "results.sends.fill": 3, "results.sends.repair": 1,
	} {
		m := measureByID(t, ms, id)
		if m.Gated || m.State != measurePass || m.Value == nil || *m.Value != want {
			t.Errorf("%s is %+v, want a reported %g", id, m, want)
		}
	}
	if m := measureByID(t, ms, "results.history.counts"); m.Value == nil || *m.Value != 1 {
		t.Errorf("results.history.counts is %+v, want the least count, 1", m)
	}
}

func TestTheResultsHistoryCountsLineNeedsEachCountAboveZero(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Answers[historyCaptureBefore] = histCapture(historyCaptureBefore, "at_basis")
	m := wantHistoryState(t, historyMeasuresOf(h), "results.history.counts", measureUnmeasured, "no no before the moves")
	if !strings.Contains(m.Reason, "nos before the moves") || !strings.Contains(m.Reason, "answers the moves changed") {
		t.Errorf("results.history.counts names %q, want the nos before the moves and the answers the moves changed", m.Reason)
	}

	h = goodHistory()
	h.Feed.Results[0].Recorded = false
	m = wantHistoryState(t, historyMeasuresOf(h), "results.history.counts", measureUnmeasured, "a carried result whose write was not recorded")
	if !strings.Contains(m.Reason, "FED-1") || !strings.Contains(m.Reason, histF1) {
		t.Errorf("results.history.counts names %q, want FED-1's write at %s", m.Reason, histF1)
	}

	h = goodHistory()
	delete(h.Answers, historyCaptureBefore)
	wantHistoryState(t, historyMeasuresOf(h), "results.history.counts", measureUnmeasured, "no before capture")
}

func TestTheCompleteReadsFailWithoutARouteOrWithAGitHubCall(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Window.Reads = slices.DeleteFunc(h.Window.Reads, func(r historyRead) bool { return r.Class == historyReadComplete && r.Route == historyRouteV2 })
	m := wantHistoryState(t, historyMeasuresOf(h), "results.complete_reads.v2", measureFail, "no complete read of v2")
	if m.Value == nil || *m.Value != 0 {
		t.Errorf("results.complete_reads.v2 is %v, want 0", m.Value)
	}

	h = goodHistory()
	h.Access.Reads["loadgen-results-history/complete/1"] = historyAccessLine{Status: 200, GitHubCalls: new(int64(2))}
	m = wantHistoryState(t, historyMeasuresOf(h), "results.complete_reads.github_calls", measureFail, "a complete read that sent 2 requests")
	if m.Value == nil || *m.Value != 2 {
		t.Errorf("results.complete_reads.github_calls is %v, want 2", m.Value)
	}

	h = goodHistory()
	h.Window.Reads[0].NotKnown, h.Window.Reads[0].Reasons = 1, []string{"check after: pass_stands unknown (read_failed)"}
	m = wantHistoryState(t, historyMeasuresOf(h), "results.complete_reads.not_known", measureFail, "a complete read not known")
	if !strings.Contains(m.Reason, "pass_stands unknown") {
		t.Errorf("results.complete_reads.not_known names %q, want the read's reason", m.Reason)
	}
}

func TestNonComparisonSendsFailEveryOtherGitHubRequest(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Access.Get = historyGetSends{Lines: 20, Differing: 1, NonComparison: 1, First: "GET /api/v1/issues/FED-1/results: github_calls 1, github_comparison_calls 0"}
	m := wantHistoryState(t, historyMeasuresOf(h), "results.get.non_comparison_sends", measureFail, "a line that sent a non-comparison request")
	if m.Value == nil || *m.Value != 1 || m.Basis == nil || m.Basis.AtOrBelow != 19 || m.Basis.Total != 20 || !strings.Contains(m.Reason, "FED-1") {
		t.Errorf("results.get.non_comparison_sends is %+v, want 1 send on 1 of 20 lines, naming the line", m)
	}

	for _, c := range []struct {
		name string
		fake map[string]int
		want measureState
	}{
		{"a commit's pull requests", map[string]int{githubfake.DependencyCommitPulls: 1}, measureFail},
		{"a comparison of two fixed commits in another page shape", map[string]int{githubfake.DependencyComparisonOtherPage: 1}, measureFail},
		{"a fixed comparison as per_page=1&page=2 and a token mint", map[string]int{githubfake.DependencyFixedComparison: 1, githubfake.DependencyToken: 1}, measurePass},
	} {
		h := goodHistory()
		h.Access.Reads["loadgen-results-history/capture-head/1"] = historyAccessLine{Status: 200, GitHubCalls: new(int64(2))}
		h.Answers[historyCaptureHead].Reads[0].Fake = c.fake
		wantHistoryState(t, historyMeasuresOf(h), "results.get.non_comparison_sends", c.want, c.name)
	}

	h = goodHistory()
	h.Answers[historyCaptureHead].Reads[0].Fake = map[string]int{githubfake.DependencyMergeState: 1}
	h.Answers[historyCaptureHead].Reads[0].Baseline = map[string]int{githubfake.DependencyMergeState: 1}
	wantHistoryState(t, historyMeasuresOf(h), "results.get.non_comparison_sends", measureUnmeasured, "a send the baseline beside it explains")

	h = goodHistory()
	h.Access.Get = historyGetSends{Lines: 20, NoCalls: 3}
	wantHistoryState(t, historyMeasuresOf(h), "results.get.non_comparison_sends", measureUnmeasured, "lines that write no github_calls")
	h.Access.Get = historyGetSends{}
	wantHistoryState(t, historyMeasuresOf(h), "results.get.non_comparison_sends", measureUnmeasured, "no results GET line")
}

// Control 3: a results read that reads GitHub's check runs again fails results.get.sends.ci,
// whatever github_calls Dispatch reports; a send the baseline beside it also saw, or no read
// counted by dependency, leaves the line unmeasured.
func TestGetSendsFailEachDependencyAReadSent(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Answers[historyCaptureHead].Reads[2].Fake = map[string]int{githubfake.DependencyCI: 3}
	ms := historyMeasuresOf(h)
	m := wantHistoryState(t, ms, "results.get.sends.ci", measureFail, "a read that read 3 check runs while Dispatch reported none")
	if m.Value == nil || *m.Value != 3 {
		t.Errorf("results.get.sends.ci is %v, want 3", m.Value)
	}
	wantHistoryState(t, ms, "results.get.sends.merge_state", measurePass, "a read that read check runs alone")
	wantHistoryState(t, ms, "results.get.non_comparison_sends", measureFail, "a read that read 3 check runs")

	h = goodHistory()
	h.Answers[historyCaptureHead].Reads[2].Fake = map[string]int{githubfake.DependencyDefaultBranch: 1}
	h.Answers[historyCaptureHead].Reads[2].Baseline = map[string]int{githubfake.DependencyDefaultBranch: 2}
	wantHistoryState(t, historyMeasuresOf(h), "results.get.sends.default_branch", measureUnmeasured, "a send the baseline also saw")

	h = goodHistory()
	h.Answers[historyCaptureHead].Reads[2].Fake = map[string]int{githubfake.DependencyDefaultBranch: 1}
	h.Answers[historyCaptureHead].Reads[2].Baseline = nil
	wantHistoryState(t, historyMeasuresOf(h), "results.get.sends.default_branch", measureUnmeasured, "a send with no baseline")

	h = goodHistory()
	for i := range h.Answers[historyCaptureHead].Reads {
		h.Answers[historyCaptureHead].Reads[i].Fake = nil
	}
	wantHistoryState(t, historyMeasuresOf(h), "results.get.sends.ci", measureUnmeasured, "no read counted by dependency")

	h = goodHistory()
	delete(h.Answers, historyCaptureHead)
	wantHistoryState(t, historyMeasuresOf(h), "results.get.sends.ci", measureUnmeasured, "no head capture")
}

// Control 1: a results read that answers unread for a whole head's CI check fails the line, on
// either route.
func TestCIUnreadAtAWholeHeadFails(t *testing.T) {
	t.Parallel()
	for _, route := range []string{historyRouteV1, historyRouteV2} {
		h := goodHistory()
		h.Answers[historyCaptureHead].Issues[0].Routes[route] = historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-fed", histF1, "at_basis", ""), histCI("unread")}}
		m := wantHistoryState(t, historyMeasuresOf(h), "results.answers.ci_unread_whole_heads", measureFail, "a whole head's CI unread on "+route)
		if m.Value == nil || *m.Value != 1 || !strings.Contains(m.Reason, histWhole) || !strings.Contains(m.Reason, route) {
			t.Errorf("results.answers.ci_unread_whole_heads is %+v, want 1 naming the head and %s", m, route)
		}
	}
	h := goodHistory()
	h.Whole = nil
	wantHistoryState(t, historyMeasuresOf(h), "results.answers.ci_unread_whole_heads", measureUnmeasured, "no subject at a whole head")
}

// Controls 4, 5 and 6: a fed or filled issue whose head answer differs from main's fails the
// line; a left-out issue is not compared; without a main capture the line is unmeasured.
func TestAnswersThatDifferFromMainFail(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Answers[historyCaptureHead].Issues[1].Routes[historyRouteV2] = historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-fill", histF1, "unknown", "not_recorded")}}
	m := wantHistoryState(t, historyMeasuresOf(h), "results.answers.differ_from_main", measureFail, "a filled issue's result unknown where main's is at_basis")
	if m.Value == nil || *m.Value != 1 || !strings.Contains(m.Reason, "FILL-1 v2") {
		t.Errorf("results.answers.differ_from_main is %+v, want 1 naming FILL-1's v2 answer", m)
	}

	h = goodHistory()
	h.Answers[historyCaptureHead].Issues[2].Routes[historyRouteV1] = historyRouteAnswer{Status: 200, Checks: []historyCheck{{BlockID: "after", ComparedWith: []historyBasis{}, PassAnswer: "no"}}}
	wantHistoryState(t, historyMeasuresOf(h), "results.answers.differ_from_main", measurePass, "a left-out issue that differs")

	h = goodHistory()
	delete(h.Answers, historyCaptureMain)
	wantHistoryState(t, historyMeasuresOf(h), "results.answers.differ_from_main", measureUnmeasured, "no main capture")
}

// Every stale read comes after branch_tips named the push's tip and sends no GitHub request;
// each answers a stale result unknown with not_recorded until it turns known, and then as the
// fake's tip at the read's time says, never unknown again; each stale result turns known.
func TestTheStaleNoLineFailsEachBreach(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		fault func(h *resultsHistoryInput)
		want  measureState
	}{
		{"a read before known answers read_failed", func(h *resultsHistoryInput) { h.Window.Reads[2].Answer = histStaleAnswer("unknown", "read_failed") }, measureFail},
		{"a known answer the fake's tip does not hold", func(h *resultsHistoryInput) { h.Window.Reads[4].Answer = histStaleAnswer("at_basis", "") }, measureFail},
		{"a known at_basis where the fake's tip held the commit", func(h *resultsHistoryInput) {
			h.Window.Reads[4].Answer = histStaleAnswer("at_basis", "")
			h.Tips[2].Held = true
		}, measurePass},
		{"a read sent a request", func(h *resultsHistoryInput) {
			h.Access.Reads["loadgen-results-history/stale/4"] = historyAccessLine{Status: 200, GitHubCalls: new(int64(1))}
		}, measureFail},
		{"a read before branch_tips named the tip", func(h *resultsHistoryInput) { h.StaleTip.StoredAt = histAt.Add(time.Second) }, measureFail},
		{"unknown again after a read knew it", func(h *resultsHistoryInput) {
			later := h.Window.Reads[3]
			later.ID, later.At = 7, histAt.Add(20*time.Second)
			h.Window.Reads = append(h.Window.Reads, later)
			h.Access.Reads["loadgen-results-history/stale/7"] = historyAccessLine{Status: 200, GitHubCalls: new(int64(0))}
		}, measureFail},
		{"the answer never turned known", func(h *resultsHistoryInput) { h.Window.Reads[4].Answer = histStaleAnswer("unknown", "not_recorded") }, measureFail},
		{"no read answered not known", func(h *resultsHistoryInput) { h.Window.Reads = slices.Delete(h.Window.Reads, 2, 4) }, measureFail},
		{"a read holds no stale result", func(h *resultsHistoryInput) {
			h.Window.Reads[2].Answer = &historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-other", histF1, "unknown", "not_recorded")}}
		}, measureFail},
		{"a read with no access line", func(h *resultsHistoryInput) { delete(h.Access.Reads, "loadgen-results-history/stale/3") }, measureUnmeasured},
		{"a known answer with no tip to judge it on", func(h *resultsHistoryInput) { h.Tips = h.Tips[:2] }, measureUnmeasured},
		{"branch_tips never named the tip", func(h *resultsHistoryInput) { h.StaleTip.StoredAt = time.Time{} }, measureUnmeasured},
		{"no stale read ran", func(h *resultsHistoryInput) {
			h.Window.Reads = slices.DeleteFunc(h.Window.Reads, func(r historyRead) bool { return r.Class == historyReadStale })
		}, measureUnmeasured},
		{"no stale no planned", func(h *resultsHistoryInput) { h.Stale = nil }, measureUnmeasured},
	} {
		h := goodHistory()
		c.fault(h)
		wantHistoryState(t, historyMeasuresOf(h), "results.stale_no", c.want, c.name)
	}
}

// A left-out read must hold a not-known item whose cause line names a commit of its left-out
// heads, no watch of a withheld fact may match since it was armed, and no unread fact's
// failed_by in the head capture's record may name a results GET; the line is unmeasured where no
// head qualified, no left-out read ran, or the record or a watch cannot be read whole.
func TestTheWithheldLineFailsEachBreach(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		fault func(h *resultsHistoryInput)
		want  measureState
	}{
		{"no cause line", func(h *resultsHistoryInput) {
			h.Access.Reads["loadgen-results-history/withheld/6"] = historyAccessLine{Status: 200, GitHubCalls: new(int64(0)), LogID: "log-w"}
		}, measureFail},
		{"a cause line naming another commit", func(h *resultsHistoryInput) {
			h.Access.Reads["loadgen-results-history/withheld/6"] = historyAccessLine{Status: 200, GitHubCalls: new(int64(0)), LogID: "log-w", Caused: true, CauseCommits: []string{histF1}}
		}, measureFail},
		{"the left-out read known", func(h *resultsHistoryInput) {
			h.Window.Reads[5].NotKnown, h.Window.Reads[5].Answer = 0, &historyRouteAnswer{Status: 200, Checks: []historyCheck{{BlockID: "after", PassAnswer: "no"}}}
		}, measureFail},
		{"a watch matched outside every left-out read", func(h *resultsHistoryInput) { h.Window.Rules["watch-left"] = githubfake.RuleCounts{Matched: 1} }, measureFail},
		{"an unread row names a GET", func(h *resultsHistoryInput) {
			h.Access.UnreadNamed = []string{"commit_holds_unread names the log id log-g of GET /api/v1/issues/LEFT-1/results"}
		}, measureFail},
		{"no unread facts", func(h *resultsHistoryInput) { h.Facts = nil }, measureUnmeasured},
		{"main's unread facts", func(h *resultsHistoryInput) { h.Facts.Label = historyCaptureMain }, measureUnmeasured},
		{"a home the capture did not read", func(h *resultsHistoryInput) { delete(h.Facts.FailedBy, "pull_request_merge_unread") }, measureUnmeasured},
		{"a watch the fake does not report", func(h *resultsHistoryInput) { delete(h.Window.Rules, "watch-left") }, measureUnmeasured},
		{"a plan with no watch", func(h *resultsHistoryInput) { h.Watches = nil }, measureUnmeasured},
		{"no left-out read", func(h *resultsHistoryInput) {
			h.Window.Reads = slices.DeleteFunc(h.Window.Reads, func(r historyRead) bool { return r.Class == historyReadWithheld })
		}, measureUnmeasured},
	} {
		h := goodHistory()
		c.fault(h)
		wantHistoryState(t, historyMeasuresOf(h), "results.withheld", c.want, c.name)
	}

	h := goodHistory()
	h.LeftOut = historyLeftOut{Rule: "closed unmerged heads on closed issues", Refused: map[string]int{"issue open": 4}}
	m := wantHistoryState(t, historyMeasuresOf(h), "results.withheld", measureUnmeasured, "no head qualified")
	if !strings.Contains(m.Reason, "closed unmerged heads on closed issues") || !strings.Contains(m.Reason, "issue open 4") {
		t.Errorf("results.withheld names %q, want the plan's rule and the refused issues", m.Reason)
	}
}

// The refused write's first try answers 503 GITHUB_UNREADABLE with a Retry-After, the fake
// refused its pair read once, a later try records it, and its result stands on both routes as in
// main's capture (control 6: a refused pair read that records the result unread answers 2xx at
// once and reads unknown after).
func TestTheRefusedWriteLineFailsEachBreach(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		fault func(h *resultsHistoryInput)
		want  measureState
	}{
		{"the first try recorded", func(h *resultsHistoryInput) { h.Window.Results[0].Tries = []historyTry{{Status: 201}} }, measureFail},
		{"the first try 502", func(h *resultsHistoryInput) { h.Window.Results[0].Tries[0] = historyTry{Status: 502, RetryAfter: "5"} }, measureFail},
		{"no Retry-After", func(h *resultsHistoryInput) { h.Window.Results[0].Tries[0].RetryAfter = "" }, measureFail},
		{"no later try recorded", func(h *resultsHistoryInput) { h.Window.Results[0].Tries[1].Status = 503 }, measureFail},
		{"the fake refused the pair twice", func(h *resultsHistoryInput) {
			h.Window.Rules["refuse-write"] = githubfake.RuleCounts{Matched: 3, Refused: 2}
		}, measureFail},
		{"the result unknown where main's stands", func(h *resultsHistoryInput) {
			h.Answers[historyCaptureHead].Issues[4].Routes[historyRouteV2] = historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-ref", histRefus, "unknown", "not_recorded")}}
		}, measureFail},
		{"no refused write", func(h *resultsHistoryInput) { h.Window.Results = nil }, measureUnmeasured},
		{"no count of the refusal rule", func(h *resultsHistoryInput) { delete(h.Window.Rules, "refuse-write") }, measureUnmeasured},
		{"no main capture", func(h *resultsHistoryInput) { delete(h.Answers, historyCaptureMain) }, measureUnmeasured},
	} {
		h := goodHistory()
		c.fault(h)
		wantHistoryState(t, historyMeasuresOf(h), "results.refused_write", c.want, c.name)
	}
}

func historyMovesFixture() (resultsHistoryPlan, map[string]string) {
	sha := map[string]string{"root": historySHA(10), "M": historySHA(11), "T0": historySHA(12), "F1": historySHA(13), "X": historySHA(14)}
	commit := func(name string, parents ...string) githubfake.Commit {
		c := githubfake.Commit{SHA: sha[name], Message: name}
		for _, p := range parents {
			c.Parents = append(c.Parents, sha[p])
		}
		return c
	}
	plan := resultsHistoryPlan{
		Issues: []historyIssue{{Key: "FED-1", Repo: "acme/widgets", Class: historyClassFed}},
		History: githubfake.History{Repositories: []githubfake.RepositoryHistory{{
			Repository: "acme/widgets", DefaultBranch: "main", Branches: map[string]string{"main": sha["T0"]},
			Commits: []githubfake.Commit{commit("root"), commit("M", "root"), commit("T0", "M"), commit("F1", "T0"), commit("X", "root")},
		}}},
	}
	return plan, sha
}

func historyMovedRead(id int64, class string, at time.Time, commit, answer, merge string) historyRead {
	return historyRead{ID: id, Class: class, Route: historyRouteV1, Issue: "FED-1", At: at, Status: 200, Answer: &historyRouteAnswer{Status: 200, Checks: []historyCheck{{
		BlockID: "after", ComparedWith: []historyBasis{{Kind: "branch", Branch: "main", MergeCommit: merge}}, PassAnswer: "no",
		Results: []historyStanding{{ID: fmt.Sprintf("r-%d", id), Commit: commit, Answer: answer}},
	}}}}
}

// Each read after a move was stored is judged on the fake's tip at the read's time: a result
// whose commit that tip holds, and that holds the basis's merge, may not stand other_commit. A
// read before the move was stored, a read while the fake's tip is a move not yet stored, a commit
// the tip does not hold and a commit a forced move dropped are not reuses.
func TestTheMovesFactsFindAReusedNo(t *testing.T) {
	t.Parallel()
	plan, sha := historyMovesFixture()
	t0 := histAt
	window := &historyWindowRecord{
		Moves: []githubfake.MoveRecord{{Repository: "acme/widgets", Branch: "main", Tip: sha["F1"], At: t0}},
		Steps: []historyStepRun{{Kind: historyStepPush, Repo: "acme/widgets", Branch: "main", Tip: sha["F1"], PushedAt: t0, StoredAt: t0.Add(2 * time.Second)}},
		Reads: []historyRead{
			historyMovedRead(1, historyReadComplete, t0.Add(time.Second), sha["F1"], "other_commit", sha["M"]),
			historyMovedRead(2, historyReadMoved, t0.Add(3*time.Second), sha["F1"], "other_commit", sha["M"]),
			historyMovedRead(3, historyReadMoved, t0.Add(3*time.Second), sha["X"], "other_commit", sha["M"]),
			historyMovedRead(4, historyReadMoved, t0.Add(3*time.Second), sha["F1"], "at_basis", sha["M"]),
			historyMovedRead(5, historyReadCapture, t0.Add(3*time.Second), sha["F1"], "other_commit", sha["M"]),
		},
	}
	facts := historyMovesOf(plan, window)
	if facts.Unread != "" || facts.Examined != 3 || len(facts.Reused) != 1 || !strings.Contains(facts.Reused[0], "moved read 2 ") || len(facts.Unstored)+len(facts.Unexamined) != 0 {
		t.Errorf("the moves facts are %+v, want reads 2, 3 and 4 examined and read 2's reused no alone", facts)
	}

	window.Moves = append(window.Moves, githubfake.MoveRecord{Repository: "acme/widgets", Branch: "main", Tip: sha["T0"], At: t0.Add(time.Minute)})
	window.Steps = append(window.Steps, historyStepRun{Kind: historyStepForced, Repo: "acme/widgets", Branch: "main", Tip: sha["T0"], StoredAt: t0.Add(70 * time.Second)})
	window.Reads = []historyRead{
		historyMovedRead(1, historyReadMoved, t0.Add(3*time.Second), sha["F1"], "at_basis", sha["M"]),
		historyMovedRead(2, historyReadMoved, t0.Add(65*time.Second), sha["F1"], "other_commit", sha["M"]),
		historyMovedRead(3, historyReadStale, t0.Add(2*time.Minute), sha["F1"], "other_commit", sha["M"]),
	}
	if facts := historyMovesOf(plan, window); facts.Examined != 2 || len(facts.Reused) != 0 || len(facts.Unexamined) != 0 {
		t.Errorf("reads while the forced move was not yet stored, and after it dropped F1, gave %+v, want reads 1 and 3 examined and no reuse", facts)
	}

	window.Reads = window.Reads[:1]
	if facts := historyMovesOf(plan, window); len(facts.Unexamined) != 1 || !strings.Contains(facts.Unexamined[0], sha["T0"]) {
		t.Errorf("a stored move no read saw gave %+v, want it unexamined", facts)
	}

	window.Steps[0].StoredAt = time.Time{}
	if facts := historyMovesOf(plan, window); len(facts.Unstored) != 0 {
		t.Errorf("a move the next stored move passed gave %+v, want it not counted unstored", facts)
	}
	window.Steps[1].StoredAt = time.Time{}
	if facts := historyMovesOf(plan, window); len(facts.Unstored) != 2 || !strings.Contains(facts.Unstored[1], sha["T0"]) {
		t.Errorf("two moves branch_tips never named gave %+v, want both unstored", facts)
	}

	if facts := historyMovesOf(plan, &historyWindowRecord{}); facts.Unread == "" {
		t.Errorf("a window with no move gave %+v, want it unread", facts)
	}
}

func TestTheMovesLineFailsAReusedNoAndNeedsEveryMoveSeen(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		facts historyMovesFacts
		want  measureState
	}{
		{"a reused no", historyMovesFacts{Examined: 3, Reused: []string{"moved read 2 of FED-1: result r-2 stands other_commit"}}, measureFail},
		{"a move never stored", historyMovesFacts{Examined: 3, Unstored: []string{"acme/widgets main to " + histTip}}, measureUnmeasured},
		{"a stored move no read saw", historyMovesFacts{Examined: 3, Unexamined: []string{"acme/widgets main to " + histTip}}, measureUnmeasured},
		{"no read after a move", historyMovesFacts{}, measureUnmeasured},
	} {
		h := goodHistory()
		h.Moves = c.facts
		wantHistoryState(t, historyMeasuresOf(h), "results.moves.no_reused", c.want, c.name)
	}
}

// The stale reads' tips come from the fake's moves at each read's time: before the push the plan's
// tip, after it the push's tip, and the commit is held where that tip holds it and it holds the
// basis's merge.
func TestTheStaleTipsComeFromTheFakesMoves(t *testing.T) {
	t.Parallel()
	plan, sha := historyMovesFixture()
	t0 := histAt
	window := &historyWindowRecord{
		Moves: []githubfake.MoveRecord{{Repository: "acme/widgets", Branch: "main", Tip: sha["F1"], At: t0}},
		Reads: []historyRead{
			historyMovedRead(1, historyReadStale, t0.Add(-time.Second), sha["F1"], "other_commit", sha["M"]),
			historyMovedRead(2, historyReadStale, t0.Add(time.Second), sha["F1"], "unknown", sha["M"]),
			historyMovedRead(3, historyReadStale, t0.Add(time.Second), sha["X"], "other_commit", sha["M"]),
		},
	}
	stale := []historyResult{{Issue: "FED-1", Commit: sha["F1"]}, {Issue: "FED-1", Commit: sha["X"]}}
	tips := newHistoryTimeline(plan, window).staleTips(window, stale)
	want := []historyTipFact{
		{Class: historyReadStale, Read: 1, Result: "r-1", Branch: "main", Tip: sha["T0"], Held: false},
		{Class: historyReadStale, Read: 2, Result: "r-2", Branch: "main", Tip: sha["F1"], Held: true},
		{Class: historyReadStale, Read: 3, Result: "r-3", Branch: "main", Tip: sha["F1"], Held: false},
	}
	if !slices.Equal(tips, want) {
		t.Errorf("the stale tips are %+v, want %+v", tips, want)
	}
}

func TestTheFillLineIsGatedOnItsRecord(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		fill *historyFill
		want measureState
	}{
		{"a fill turned off", &historyFill{Placement: "off"}, measurePass},
		{"a build without the fill", &historyFill{Placement: "before-window", Absent: true, Why: "the build lists no results-fill"}, measureUnmeasured},
		{"no fill record", nil, measureUnmeasured},
		{"a fill at a minute that ended in the window", &historyFill{Placement: "at-minute:5", Started: histAt, Ended: histAt.Add(time.Minute), Exit: new(0)}, measurePass},
	} {
		h := goodHistory()
		h.Fill = c.fill
		ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: goodHistoryDelta()}, ResultsHistory: h, Measured: reportWindow{From: histAt.Add(-time.Minute), To: histAt.Add(time.Hour)}})
		wantHistoryState(t, ms, "results.fill", c.want, c.name)
	}
}

func TestTheResultsRouteLinesAreGatedUnderTheHistoryPart(t *testing.T) {
	t.Parallel()
	named := &githubFakeWindow{URL: "http://github-fake:9022"}
	delta := goodHistoryDelta()
	moveObs(delta, "GET", resultsV2, "2xx", 0.05, "2xx", 2.5)
	moveObs(delta, "GET", resultsV2, "2xx", 0.05, "2xx", 2.5)
	githubRequests(delta, "results", 400)
	under := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, ResultsHistory: goodHistory(), GitHubFake: named})
	wantHistoryState(t, under, "results.route.GET /api/v2/issues/{key}/checks.p99", measureFail, "2 slow reads of 100")
	wantHistoryState(t, under, "results.route.GET /api/v1/issues/{key}/results.5xx_rate", measurePass, "no 5xx")
	perRead := measureByID(t, under, "results.github_requests_per_read")
	if perRead.Gated || perRead.State != measureFail || perRead.Value == nil || !strings.Contains(perRead.Reason, "fixed commits") {
		t.Errorf("results.github_requests_per_read under the part is %+v, want reported, its value kept, naming the fixed-commit comparison", perRead)
	}
	without := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, ResultsMix: true, GitHubFake: named})
	if m := measureByID(t, without, "results.route.GET /api/v2/issues/{key}/checks.p99"); m.Gated {
		t.Errorf("without the part the route's p99 is %+v, want reported", m)
	}
	if hasMeasure(without, "results.route.GET /api/v2/issues/{key}/checks.5xx_rate") {
		t.Error("without the part the run holds a route 5xx line")
	}
	if m := measureByID(t, without, "results.github_requests_per_read"); !m.Gated || m.State != measureFail {
		t.Errorf("without the part results.github_requests_per_read is %+v, want a gated fail", m)
	}
	idle := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, ResultsHistory: goodHistory()})
	wantHistoryState(t, idle, "results.route.GET /api/v1/issues/{key}/results.p95", measureUnmeasured, "no results read in the window")
	wantHistoryState(t, idle, "results.route.GET /api/v1/issues/{key}/results.5xx_rate", measureUnmeasured, "no results read in the window")
}

func historyStepFiles(t *testing.T, dir string) {
	t.Helper()
	plan, sha := historyMovesFixture()
	plan.Schema = 1
	plan.Issues = slices.Clone(histIssues)
	plan.LeftOut = historyLeftOut{Rule: "heads merged over 30 days ago or closed unmerged, on closed issues with no explicit link", Issues: 1, Eligible: 1}
	plan.Heads = []historyHead{{Repo: "acme/widgets", SHA: histWhole, IssueKey: "FED-1", Class: historyClassFed, Whole: true},
		{Repo: "acme/widgets", Number: 9, SHA: histLeft, IssueKey: "LEFT-1", Class: historyClassLeftOut}, {Repo: "acme/widgets", SHA: sha["X"], Class: historyClassFed}}
	plan.Watches = []githubfake.Rule{{ID: "watch-left"}}
	plan.Prewindow.Results = []historyResult{{Issue: "FED-1", Commit: histF1, Kind: historyResultOffBranch, Carried: histTip},
		{Issue: "STALE-1", Commit: histStale, Kind: historyResultStaleNo}}
	plan.Window = []historyStep{{Kind: historyStepPush, Move: &githubfake.Move{Repository: "acme/widgets", Branch: "main", Tip: histTip}},
		{Kind: historyStepStaleOpen, After: histTip, Issues: []string{"STALE-1"}},
		{Kind: historyStepForced, Rule: &githubfake.Rule{ID: "refuse-forced", Status: 502, Times: 1}},
		{Kind: historyStepResult, Result: &historyResult{Issue: "REF-1", Kind: historyResultRefusedWrite, Refuse: &githubfake.Rule{ID: "refuse-write", Status: 502, Times: 1}}},
		{Kind: historyStepResult, Rule: &githubfake.Rule{ID: "refuse-never", Status: 502}}}
	writeJudgeStepJSON(t, dir, resultsHistoryPlanFile, plan)
	h := goodHistory()
	writeJudgeStepJSON(t, dir, resultsHistoryFeedFile, h.Feed)
	h.Window.Reads[0].Answer = &historyRouteAnswer{Status: 200, Checks: histChecks("FED-1", "at_basis")}
	writeJudgeStepJSON(t, dir, resultsHistoryWindowFile, h.Window)
	writeJudgeStepJSON(t, dir, resultsHistoryFillFile, h.Fill)
	writeJudgeStepJSON(t, dir, "results-history-unread-head.json", histUnreadFacts(historyCaptureHead, map[string][]string{"commit_holds_unread": {"g2"}}))
	for _, label := range []string{historyCaptureBefore, historyCaptureHead, historyCaptureMain} {
		writeJudgeStepJSON(t, dir, fmt.Sprintf("results-history-answers-%s.json", label), h.Answers[label])
	}
}

func historyAccessLogLine(route, path, agent, extra string) string {
	return fmt.Sprintf(`time=2026-12-01T12:10:00.000Z level=INFO msg="dispatch: request" method=GET route=%s path=%s caller_kind=personal-token caller=alice host=h:8766 address=192.0.2.1 peer=192.0.2.1 user_agent=%s status=200 elapsed_ms=12 bytes=900 db_ms=2 db_calls=3 db_wait_ms=0 roster_wait_ms=0 %s`,
		route, path, agent, extra)
}

// judge-input keeps the plan's facts and the records, and reads Dispatch's logs: each history
// read's access line by its User-Agent, a cause line's commits on the read whose log_id it
// carries, the results GETs of the build under test that sent other than comparisons, each GET
// an unread fact's failed_by names, and the result writes' github_calls in the window, each request
// once though two logs hold its line; main's log and main's capture reads are not the build under
// test. A rule that refuses no time is no refusal rule. Only stale and left-out reads keep answers.
func TestJudgeInputReadsTheResultsHistoryPart(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	historyStepFiles(t, dir)
	post := func(line string) string { return strings.Replace(line, "method=GET", "method=POST", 1) }
	lines := []string{
		historyAccessLogLine(resultsV1, "/api/v1/issues/FED-1/results", "loadgen-results-history/complete/1", "github_calls=0 github_comparison_calls=0 log_id=g1"),
		historyAccessLogLine(resultsV2, "/api/v2/issues/FED-1/checks", "loadgen-results-history/complete/2", "github_calls=2 github_comparison_calls=2 log_id=g2"),
		historyAccessLogLine(resultsV1, "/api/v1/issues/FED-1/results", "dispatch/1.0", "github_calls=1 log_id=g3"),
		`time=2026-12-01T12:10:00.000Z level=INFO msg="dispatch: a results read could not learn a fact its answer rests on" log_id=g4 repository=acme/widgets commit=` + histLeft,
		historyAccessLogLine(resultsV1, "/api/v1/issues/LEFT-1/results", "loadgen-results-history/withheld/6", "github_calls=0 log_id=g4"),
		historyAccessLogLine(resultsV1, "/api/v1/issues/FED-1/results", "loadgen-results-history/capture-main/1", "github_calls=5 log_id=g5"),
		historyAccessLogLine("/api/v1/issues/{key}", "/api/v1/issues/FED-1", "loadgen-results-history/complete/9", "github_calls=4"),
		post(historyAccessLogLine("/api/v2/issues/{key}/results", "/api/v2/issues/REF-1/results", "loadgen-results-history/write/1", "github_calls=3 log_id=g8")),
	}
	if err := os.WriteFile(filepath.Join(dir, "results-history-dispatch-head.log"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mainLog := historyAccessLogLine(resultsV1, "/api/v1/issues/FED-1/results", "dispatch/1.0", "github_calls=7 log_id=g6") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "results-history-dispatch-main.log"), []byte(mainLog), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "results-history-dispatch-before.log"), []byte(lines[2]+"\n"+lines[1]+"\n"+lines[7]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	j := readAssembledInput(t, dir)
	h := j.ResultsHistory
	if h == nil || h.Unread != "" || h.FillOnly {
		t.Fatalf("judge-input kept the results history as %+v, want it read", h)
	}
	if !slices.Equal(h.Whole, []string{histWhole}) || !slices.Equal(h.Watches, []string{"watch-left"}) || !slices.Equal(h.Refusals, []string{"refuse-forced", "refuse-write"}) ||
		len(h.Stale) != 1 || h.Stale[0].Commit != histStale || len(h.Carried) != 1 || h.Carried[0].Commit != histF1 || !slices.Equal(h.Withheld["LEFT-1"], []string{histLeft}) ||
		len(h.Answers) != 3 || h.Fill == nil || h.Facts == nil || h.Facts.Label != historyCaptureHead {
		t.Errorf("judge-input kept %+v, want the plan's whole head, watch, refusal rules, carried and stale results, left-out head, three captures, the fill and the head's unread facts", h)
	}
	if h.StaleTip.Tip != histTip || !h.StaleTip.StoredAt.Equal(histAt.Add(-time.Second)) || len(h.Tips) != 3 {
		t.Errorf("judge-input kept the stale tip %+v and %d tip facts, want the push's tip stored a second before the reads and one fact for each stale read", h.StaleTip, len(h.Tips))
	}
	if got := h.Access.Get; got.Lines != 4 || got.Differing != 1 || got.NonComparison != 1 || !strings.Contains(got.First, "dispatch/1.0") {
		t.Errorf("the results GET lines sum to %+v, want 4 lines of the build under test, 1 that sent a request no comparison", got)
	}
	if got := h.Access.Writes; got.Lines != 1 || got.Calls != 3 {
		t.Errorf("the result writes sum to %+v, want the one write's 3 calls", got)
	}
	if len(h.Access.UnreadNamed) != 1 || !strings.Contains(h.Access.UnreadNamed[0], "g2") || !strings.Contains(h.Access.UnreadNamed[0], "commit_holds_unread") {
		t.Errorf("the unread facts name %v, want g2's GET in commit_holds_unread alone", h.Access.UnreadNamed)
	}
	complete := h.Access.Reads["loadgen-results-history/complete/2"]
	withheld := h.Access.Reads["loadgen-results-history/withheld/6"]
	if complete.GitHubCalls == nil || *complete.GitHubCalls != 2 || complete.LogID != "g2" || complete.Caused || !withheld.Caused || !slices.Contains(withheld.CauseCommits, histLeft) || h.Access.Causes != 1 {
		t.Errorf("the access lines are complete %+v and withheld %+v (causes %d), want the complete read's 2 calls and the withheld read's cause naming %s", complete, withheld, h.Access.Causes, histLeft)
	}
	if _, kept := h.Access.Reads["loadgen-results-history/capture-main/1"]; kept {
		t.Error("judge-input kept main's capture read as the build under test's")
	}
	for _, r := range h.Window.Reads {
		if keeps := r.Class == historyReadStale || r.Class == historyReadWithheld; keeps != (r.Answer != nil) {
			t.Errorf("window read %d (%s) keeps answer %v", r.ID, r.Class, r.Answer)
		}
	}
	ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: goodHistoryDelta()}, ResultsHistory: h})
	wantHistoryState(t, ms, "results.get.non_comparison_sends", measureFail, "a results GET with a call and no comparison")
	wantHistoryState(t, ms, "results.withheld", measureFail, "an unread fact naming a results GET")
}

// A run without the results history's files holds none of its lines, and judge-input keeps no
// results_history; a run that declared the part and wrote none of its files holds each line,
// unmeasured, naming the missing files; a plan's absence beside its other files is refused.
func TestARunWithoutTheResultsHistoryHoldsNoneOfItsLines(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	j := readAssembledInput(t, dir)
	if j.ResultsHistory != nil {
		t.Fatalf("judge-input of a run without the part kept %+v", j.ResultsHistory)
	}
	b, err := os.ReadFile(filepath.Join(dir, judgeInputFile))
	if err != nil || strings.Contains(string(b), "results_history") {
		t.Errorf("judge-input.json names results_history (%v)", err)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range runJudgeMeasures(in) {
		if strings.HasPrefix(m.ID, "results.") {
			t.Errorf("a run without the part holds %s", m.ID)
		}
	}

	declared := judgeInputFixture(t)
	var sum map[string]any
	raw, err := os.ReadFile(filepath.Join(declared, summaryFileName))
	if err != nil || json.Unmarshal(raw, &sum) != nil {
		t.Fatalf("read the fixture's summary: %v", err)
	}
	sum["parts"] = []string{"results_history"}
	writeJudgeStepJSON(t, declared, summaryFileName, sum)
	j = readAssembledInput(t, declared)
	if j.ResultsHistory == nil || !strings.Contains(j.ResultsHistory.Unread, resultsHistoryPlanFile) {
		t.Fatalf("a run that declared the part and wrote nothing kept %+v, want it unread naming %s", j.ResultsHistory, resultsHistoryPlanFile)
	}
	lines := resultsHistoryMeasures(judgeInput{Window: windowSeries{Delta: goodHistoryDelta()}, ResultsHistory: j.ResultsHistory})
	if len(lines) == 0 {
		t.Fatal("a declared part with no file holds no results history line")
	}
	for _, m := range lines {
		if m.State != measureUnmeasured || !strings.Contains(m.Reason, resultsHistoryPlanFile) {
			t.Errorf("%s is %s naming %q, want unmeasured naming the missing plan", m.ID, m.State, m.Reason)
		}
	}

	orphan := judgeInputFixture(t)
	writeJudgeStepJSON(t, orphan, resultsHistoryFeedFile, goodHistory().Feed)
	j = readAssembledInput(t, orphan)
	if j.ResultsHistory == nil || !strings.Contains(j.ResultsHistory.Unread, "no "+resultsHistoryPlanFile) {
		t.Errorf("a step with a feed record and no plan kept %+v, want it unread naming the plan", j.ResultsHistory)
	}
}
