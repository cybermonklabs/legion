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
		return []historyCheck{{BlockID: "after", ComparedWith: []historyBasis{}, PassAnswer: "unknown", PassReason: "read_failed"}}
	case "STALE-1":
		return []historyCheck{histAfter("r-stale", histStale, "at_basis", "")}
	}
	return []historyCheck{histAfter("r-ref", histRefus, "at_basis", "")}
}

var histIssues = []historyIssue{
	{Key: "FED-1", Class: historyClassFed, Repo: "acme/widgets", Complete: true, Capture: true},
	{Key: "FILL-1", Class: historyClassFill, Repo: "acme/widgets", Capture: true},
	{Key: "LEFT-1", Class: historyClassLeftOut, Repo: "acme/widgets", Capture: true},
	{Key: "STALE-1", Class: historyClassFed, Repo: "acme/widgets", Stale: true, Capture: true},
	{Key: "REF-1", Class: historyClassFed, Repo: "acme/widgets", Capture: true},
}

func histCapture(label, fedAnswer string) historyAnswers {
	a := historyAnswers{Schema: 1, Label: label, At: histAt}
	var id int64
	for _, issue := range histIssues {
		ia := historyIssueAnswers{Key: issue.Key, Class: issue.Class, Routes: map[string]historyRouteAnswer{}}
		for _, route := range []string{historyRouteV1, historyRouteV2} {
			id++
			ia.Routes[route] = historyRouteAnswer{Status: 200, Checks: histChecks(issue.Key, fedAnswer)}
			a.Reads = append(a.Reads, historyRead{ID: id, Class: historyReadCapture, Route: route, Issue: issue.Key, Status: 200,
				Fake: map[string]int{githubfake.DependencyCI: 0, githubfake.DependencyFixedComparison: 0}})
		}
		a.Issues = append(a.Issues, ia)
	}
	return a
}

func histStaleAnswer(answer, reason string) *historyRouteAnswer {
	return &historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-stale", histStale, answer, reason)}}
}

// goodHistory is a results history run that passes every line: each count above 0, both routes'
// complete reads with no GitHub call, a stale result unknown (not_recorded) until it turns known
// as main answers it, a left-out read not known with its cause logged, the refused write refused
// 503 and then recorded, and head's answers equal to main's.
func goodHistory() *resultsHistoryInput {
	h := &resultsHistoryInput{
		Counts: historyPlanCounts{SeededHeads: 6, WholeHeads: 4, Runs: 9, Events: map[string]int{"pull_request": 3, "push": 2},
			FillHeads: 1, LeftOutHeads: 1, BranchMoves: 1, LatePushes: 1},
		Issues:   slices.Clone(histIssues),
		Whole:    []string{histWhole},
		Watches:  []string{"watch-left"},
		Refusals: []string{"refuse-forced", "refuse-write"},
		Stale:    &historyResult{Issue: "STALE-1", Commit: histStale, Kind: historyResultStaleNo},
		Feed: &historyFeedRecord{Deliveries: map[string]historySent{"pull_request": {Sent: 3, Answered: map[string]int{"202": 3}}},
			Results: []historyWrite{
				{Result: historyResult{Issue: "FED-1", Commit: histF1, Kind: historyResultAtHead}, Tries: []historyTry{{Status: 201}}},
				{Result: historyResult{Issue: "FILL-1", Commit: histF1, Kind: historyResultHoldsMerge}, Tries: []historyTry{{Status: 201}}},
			}},
		Window: &historyWindowRecord{
			Steps: []historyStepRun{{Kind: historyStepLatePush}},
			Results: []historyWrite{{Result: historyResult{Issue: "REF-1", Commit: histRefus, Kind: historyResultRefusedWrite},
				Tries: []historyTry{{Status: 503, Code: "GITHUB_UNREADABLE", RetryAfter: "5"}, {Status: 201}}}},
			Reads: []historyRead{
				{ID: 1, Class: historyReadComplete, Route: historyRouteV1, Issue: "FED-1", At: histAt, Status: 200},
				{ID: 2, Class: historyReadComplete, Route: historyRouteV2, Issue: "FED-1", At: histAt, Status: 200},
				{ID: 3, Class: historyReadStale, Route: historyRouteV1, Issue: "STALE-1", At: histAt, Status: 200, NotKnown: 1, Answer: histStaleAnswer("unknown", "not_recorded")},
				{ID: 4, Class: historyReadStale, Route: historyRouteV1, Issue: "STALE-1", At: histAt.Add(5 * time.Second), Status: 200, NotKnown: 1, Answer: histStaleAnswer("unknown", "not_recorded")},
				{ID: 5, Class: historyReadStale, Route: historyRouteV1, Issue: "STALE-1", At: histAt.Add(10 * time.Second), Status: 200, Answer: histStaleAnswer("at_basis", "")},
				{ID: 6, Class: historyReadWithheld, Route: historyRouteV1, Issue: "LEFT-1", At: histAt, Status: 200, NotKnown: 1,
					Answer: &historyRouteAnswer{Status: 200, Checks: histChecks("LEFT-1", "")}, Rules: map[string]int{"watch-left": 0}},
			},
			Rules: map[string]githubfake.RuleCounts{"refuse-forced": {Matched: 2, Refused: 1}, "refuse-write": {Matched: 2, Refused: 1}, "watch-left": {}},
			Moves: []githubfake.MoveRecord{{Repository: "acme/widgets", Branch: "main", Tip: histF1, At: histAt}},
		},
		Fill: &historyFill{Placement: "prewindow", Exit: new(0), LastLine: "results-fill: filled 2 heads"},
		Answers: map[string]historyAnswers{
			historyCaptureBefore: histCapture(historyCaptureBefore, "other_commit"),
			historyCaptureHead:   histCapture(historyCaptureHead, "at_basis"),
			historyCaptureMain:   histCapture(historyCaptureMain, "at_basis"),
		},
		Facts:  &historyUnreadRecord{Label: "head", FailedBy: map[string][]string{"commit_holds_unread": {"log-elsewhere"}}},
		Access: historyAccess{Files: []string{"final-metrics-a.log"}, Reads: map[string]historyAccessLine{}, Get: historyGetSends{Lines: 20}},
		Moves:  historyMovesFacts{Examined: 6},
	}
	for _, label := range []string{historyCaptureBefore, historyCaptureHead} {
		for _, r := range h.Answers[label].Reads {
			h.Access.Reads[historyUserAgent(historyCaptureClass(label), r.ID)] = historyAccessLine{Route: r.Route, Status: 200, GitHubCalls: new(int64(0))}
		}
	}
	for _, r := range h.Window.Reads {
		line := historyAccessLine{Status: 200, GitHubCalls: new(int64(0))}
		if r.Class == historyReadWithheld {
			line.LogID, line.Cause = "log-w", true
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

var historyGatedLines = []string{
	"results.history.counts",
	"results.route.GET /api/v1/issues/{key}/results.p95", "results.route.GET /api/v1/issues/{key}/results.p99", "results.route.GET /api/v1/issues/{key}/results.5xx_rate",
	"results.route.GET /api/v2/issues/{key}/checks.p95", "results.route.GET /api/v2/issues/{key}/checks.p99", "results.route.GET /api/v2/issues/{key}/checks.5xx_rate",
	"results.complete_reads.v1", "results.complete_reads.v2", "results.complete_reads.github_calls", "results.complete_reads.not_known",
	"results.get.non_comparison_sends",
	"results.get.sends.ci", "results.get.sends.commit_pulls", "results.get.sends.default_branch", "results.get.sends.merge_state",
	"results.get.sends.commit_messages", "results.get.sends.on_branch",
	"results.answers.ci_unread_whole_heads", "results.answers.differ_from_main",
	"results.stale_no", "results.withheld", "results.refused_write", "results.moves.no_reused",
}

func wantHistoryState(t *testing.T, ms []measure, id string, want measureState, about string) measure {
	t.Helper()
	m := measureByID(t, ms, id)
	if m.State != want || !m.Gated {
		t.Errorf("%s: %s is %s (gated %t, value %v, reason %q), want a gated %s", about, id, m.State, m.Gated, m.Value, m.Reason, want)
	}
	return m
}

// Each gated line of the results history passes on a good run, and each count is posted from the
// run's records: 2 results the feed recorded and the refused write the window recorded on retry,
// all on fed and filled issues; 1 no before the moves (FED-1's result at F1, other_commit) that
// the moves changed (at_basis); each refusal rule refused once and matched its retry; the window's
// GitHub requests by caller.
func TestTheResultsHistoryLinesPassOnAGoodRun(t *testing.T) {
	t.Parallel()
	ms := historyMeasuresOf(goodHistory())
	for _, id := range historyGatedLines {
		wantHistoryState(t, ms, id, measurePass, "a good run")
	}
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
	if m := measureByID(t, ms, "results.fill"); m.Gated || m.State != measurePass || !strings.Contains(m.Reason, "prewindow") || !strings.Contains(m.Reason, "filled 2 heads") {
		t.Errorf("results.fill is %+v, want a reported line naming the placement and the fill's last line", m)
	}
}

// A run whose nos before the moves number 0 does not count: results.history.counts is unmeasured,
// naming them; without the before capture the counts it needs are not counted.
func TestTheResultsHistoryCountsLineNeedsEachCountAboveZero(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Answers[historyCaptureBefore] = histCapture(historyCaptureBefore, "at_basis")
	m := wantHistoryState(t, historyMeasuresOf(h), "results.history.counts", measureUnmeasured, "no no before the moves")
	if !strings.Contains(m.Reason, "nos before the moves") || !strings.Contains(m.Reason, "answers the moves changed") {
		t.Errorf("results.history.counts names %q, want the nos before the moves and the answers the moves changed", m.Reason)
	}
	h = goodHistory()
	delete(h.Answers, historyCaptureBefore)
	wantHistoryState(t, historyMeasuresOf(h), "results.history.counts", measureUnmeasured, "no before capture")
}

// Both routes need a complete-evidence read answered 200, the complete reads' access lines no
// GitHub call and their answers no not-known item (control 2: a reverted non-CI read sends).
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

	h = goodHistory()
	delete(h.Access.Reads, "loadgen-results-history/complete/1")
	delete(h.Access.Reads, "loadgen-results-history/complete/2")
	wantHistoryState(t, historyMeasuresOf(h), "results.complete_reads.github_calls", measureUnmeasured, "no complete read's access line")
}

// Every results GET access line's github_calls must equal its github_comparison_calls (main's
// build writes none, so a call there fails), and every request the fake counted while a capture
// read that sent requests was in flight must be a fixed-commit comparison or the token; a line
// with no github_calls leaves the line unmeasured, never a pass.
func TestNonComparisonSendsFailEveryOtherGitHubRequest(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Access.Get = historyGetSends{Lines: 20, Differing: 1, NonComparison: 1, First: "GET /api/v1/issues/FED-1/results: github_calls 1, github_comparison_calls 0"}
	m := wantHistoryState(t, historyMeasuresOf(h), "results.get.non_comparison_sends", measureFail, "a line that sent a non-comparison request")
	if m.Value == nil || *m.Value != 1 || m.Basis == nil || m.Basis.AtOrBelow != 19 || m.Basis.Total != 20 || !strings.Contains(m.Reason, "FED-1") {
		t.Errorf("results.get.non_comparison_sends is %+v, want 1 send on 1 of 20 lines, naming the line", m)
	}

	h = goodHistory()
	h.Access.Reads["loadgen-results-history/capture-head/1"] = historyAccessLine{Status: 200, GitHubCalls: new(int64(1))}
	h.Answers[historyCaptureHead].Reads[0].Fake = map[string]int{githubfake.DependencyCommitPulls: 1}
	ms := historyMeasuresOf(h)
	wantHistoryState(t, ms, "results.get.non_comparison_sends", measureFail, "a capture read the fake counted a commit's pull requests for")
	wantHistoryState(t, ms, "results.get.sends.commit_pulls", measureFail, "a capture read the fake counted a commit's pull requests for")

	h = goodHistory()
	h.Access.Reads["loadgen-results-history/capture-head/1"] = historyAccessLine{Status: 200, GitHubCalls: new(int64(2))}
	h.Answers[historyCaptureHead].Reads[0].Fake = map[string]int{githubfake.DependencyFixedComparison: 1, githubfake.DependencyToken: 1}
	ms = historyMeasuresOf(h)
	wantHistoryState(t, ms, "results.get.non_comparison_sends", measurePass, "a capture read that sent a fixed comparison and a token mint")
	wantHistoryState(t, ms, "results.get.sends.on_branch", measurePass, "a capture read that sent a fixed comparison and a token mint")

	h = goodHistory()
	h.Access.Get = historyGetSends{Lines: 20, NoCalls: 3}
	wantHistoryState(t, historyMeasuresOf(h), "results.get.non_comparison_sends", measureUnmeasured, "lines that write no github_calls")
	h.Access.Get = historyGetSends{}
	wantHistoryState(t, historyMeasuresOf(h), "results.get.non_comparison_sends", measureUnmeasured, "no results GET line")
}

// A head capture read that sent requests is judged by what the fake counted while it was in
// flight, by dependency (control 3: a results read that reads GitHub's check runs again fails
// results.get.sends.ci); a read that sent requests with no fake count leaves each line unmeasured.
func TestGetSendsFailEachDependencyAReadSent(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Access.Reads["loadgen-results-history/capture-head/3"] = historyAccessLine{Status: 200, GitHubCalls: new(int64(3))}
	h.Answers[historyCaptureHead].Reads[2].Fake = map[string]int{githubfake.DependencyCI: 3}
	ms := historyMeasuresOf(h)
	m := wantHistoryState(t, ms, "results.get.sends.ci", measureFail, "a read that read 3 check runs")
	if m.Value == nil || *m.Value != 3 {
		t.Errorf("results.get.sends.ci is %v, want 3", m.Value)
	}
	wantHistoryState(t, ms, "results.get.sends.merge_state", measurePass, "a read that read check runs alone")
	wantHistoryState(t, ms, "results.get.non_comparison_sends", measureFail, "a read that read 3 check runs")

	h = goodHistory()
	h.Access.Reads["loadgen-results-history/capture-head/3"] = historyAccessLine{Status: 200, GitHubCalls: new(int64(1))}
	h.Answers[historyCaptureHead].Reads[2].Fake = nil
	wantHistoryState(t, historyMeasuresOf(h), "results.get.sends.default_branch", measureUnmeasured, "a read that sent with no fake count")

	h = goodHistory()
	delete(h.Answers, historyCaptureHead)
	wantHistoryState(t, historyMeasuresOf(h), "results.get.sends.ci", measureUnmeasured, "no head capture")
}

// Control 1: a results read that answers unread for a whole head's CI check fails the line.
func TestCIUnreadAtAWholeHeadFails(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	head := h.Answers[historyCaptureHead]
	head.Issues[0].Routes[historyRouteV1] = historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-fed", histF1, "at_basis", ""), histCI("unread")}}
	m := wantHistoryState(t, historyMeasuresOf(h), "results.answers.ci_unread_whole_heads", measureFail, "a whole head's CI unread")
	if m.Value == nil || *m.Value != 1 || !strings.Contains(m.Reason, histWhole) {
		t.Errorf("results.answers.ci_unread_whole_heads is %+v, want 1 naming the head", m)
	}
	h = goodHistory()
	h.Whole = nil
	wantHistoryState(t, historyMeasuresOf(h), "results.answers.ci_unread_whole_heads", measureUnmeasured, "no subject at a whole head")
}

// Controls 4, 5 and 6: a fed or filled issue whose head answer differs from main's fails the
// line; a left-out issue is not compared; without a main capture the line is unmeasured.
func TestAnswersThatDifferFromMainFail(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	head := h.Answers[historyCaptureHead]
	head.Issues[1].Routes[historyRouteV2] = historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-fill", histF1, "unknown", "not_recorded")}}
	m := wantHistoryState(t, historyMeasuresOf(h), "results.answers.differ_from_main", measureFail, "a filled issue's result unknown where main's is at_basis")
	if m.Value == nil || *m.Value != 1 || !strings.Contains(m.Reason, "FILL-1 v2") {
		t.Errorf("results.answers.differ_from_main is %+v, want 1 naming FILL-1's v2 answer", m)
	}

	h = goodHistory()
	head = h.Answers[historyCaptureHead]
	head.Issues[2].Routes[historyRouteV1] = historyRouteAnswer{Status: 200, Checks: []historyCheck{{BlockID: "after", ComparedWith: []historyBasis{}, PassAnswer: "no"}}}
	wantHistoryState(t, historyMeasuresOf(h), "results.answers.differ_from_main", measurePass, "a left-out issue that differs")

	h = goodHistory()
	delete(h.Answers, historyCaptureMain)
	wantHistoryState(t, historyMeasuresOf(h), "results.answers.differ_from_main", measureUnmeasured, "no main capture")
}

// The stale reads before the answer turned known each answer the stale result unknown with
// reason not_recorded and send no GitHub request, at least one does, and the first known read
// answers as main's capture does; else the line fails, and with no stale read it is unmeasured.
func TestTheStaleNoLineFailsEachBreach(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		fault func(h *resultsHistoryInput)
		want  measureState
	}{
		{"a read before known answers read_failed", func(h *resultsHistoryInput) { h.Window.Reads[2].Answer = histStaleAnswer("unknown", "read_failed") }, measureFail},
		{"a read before main's answer turned known stands other_commit", func(h *resultsHistoryInput) { h.Window.Reads[3].Answer = histStaleAnswer("other_commit", "") }, measureFail},
		{"a read before known sent a request", func(h *resultsHistoryInput) {
			h.Access.Reads["loadgen-results-history/stale/4"] = historyAccessLine{Status: 200, GitHubCalls: new(int64(1))}
		}, measureFail},
		{"the first known read differs from main", func(h *resultsHistoryInput) { h.Window.Reads[4].Answer = histStaleAnswer("other_commit", "") }, measureFail},
		{"the answer never turned known", func(h *resultsHistoryInput) { h.Window.Reads[4].Answer = histStaleAnswer("unknown", "not_recorded") }, measureFail},
		{"the first read already knew", func(h *resultsHistoryInput) { h.Window.Reads = slices.Delete(h.Window.Reads, 2, 4) }, measureFail},
		{"a read holds no stale result", func(h *resultsHistoryInput) {
			h.Window.Reads[2].Answer = &historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-other", histF1, "unknown", "not_recorded")}}
		}, measureFail},
		{"no stale read ran", func(h *resultsHistoryInput) {
			h.Window.Reads = slices.DeleteFunc(h.Window.Reads, func(r historyRead) bool { return r.Class == historyReadStale })
		}, measureUnmeasured},
		{"no main capture", func(h *resultsHistoryInput) { delete(h.Answers, historyCaptureMain) }, measureUnmeasured},
	} {
		h := goodHistory()
		c.fault(h)
		wantHistoryState(t, historyMeasuresOf(h), "results.stale_no", c.want, c.name)
	}
}

// A left-out read must hold a not-known item whose cause line Dispatch logged under its access
// line's log_id, the fake must count no read of a withheld fact while a left-out read is in
// flight (a background loop's reads of it outside every read count for nothing), and no unread
// fact's failed_by may name a results GET; without the unread facts, a read's watch counts or a
// left-out read the line is unmeasured.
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
		{"the left-out read known", func(h *resultsHistoryInput) {
			h.Window.Reads[5].NotKnown, h.Window.Reads[5].Answer = 0, &historyRouteAnswer{Status: 200, Checks: []historyCheck{{BlockID: "after", PassAnswer: "no"}}}
		}, measureFail},
		{"a watch matched during a left-out read", func(h *resultsHistoryInput) { h.Window.Reads[5].Rules = map[string]int{"watch-left": 1} }, measureFail},
		{"a watch matched outside every left-out read", func(h *resultsHistoryInput) { h.Window.Rules["watch-left"] = githubfake.RuleCounts{Matched: 1} }, measurePass},
		{"an unread row names a GET", func(h *resultsHistoryInput) {
			h.Access.UnreadNamed = []string{"commit_holds_unread names the log id log-g of GET /api/v1/issues/LEFT-1/results"}
		}, measureFail},
		{"no unread facts", func(h *resultsHistoryInput) { h.Facts = nil }, measureUnmeasured},
		{"a left-out read with no watch counts", func(h *resultsHistoryInput) { h.Window.Reads[5].Rules = nil }, measureUnmeasured},
		{"a plan with no watch", func(h *resultsHistoryInput) { h.Watches = nil }, measureUnmeasured},
		{"no left-out read", func(h *resultsHistoryInput) {
			h.Window.Reads = slices.DeleteFunc(h.Window.Reads, func(r historyRead) bool { return r.Class == historyReadWithheld })
		}, measureUnmeasured},
	} {
		h := goodHistory()
		c.fault(h)
		wantHistoryState(t, historyMeasuresOf(h), "results.withheld", c.want, c.name)
	}
}

// The refused write's first try answers 503 GITHUB_UNREADABLE with a Retry-After, a later try
// records it, and its result stands as in main's capture (control 6: a refused pair read that
// records the result unread answers 2xx at once and reads unknown after).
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
		{"the result unknown where main's stands", func(h *resultsHistoryInput) {
			h.Answers[historyCaptureHead].Issues[4].Routes[historyRouteV1] = historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-ref", histRefus, "unknown", "not_recorded")}}
		}, measureFail},
		{"no refused write", func(h *resultsHistoryInput) { h.Window.Results = nil }, measureUnmeasured},
		{"no main capture", func(h *resultsHistoryInput) { delete(h.Answers, historyCaptureMain) }, measureUnmeasured},
	} {
		h := goodHistory()
		c.fault(h)
		wantHistoryState(t, historyMeasuresOf(h), "results.refused_write", c.want, c.name)
	}
}

// historyMovesFixture is one repository's history: root, the merge M on main, main's tip T0 above
// it, F1 above T0 (off main until a move), and X off root, which holds no merge.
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

// After a move is stored, a result whose commit the moved branch's tip then holds, and that holds
// the basis's merge, may not stand other_commit; before the move is stored, at a commit the tip
// does not hold, and once a forced move drops the commit, other_commit is right. A move with no
// stored time counts 30 s after its push.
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
	if facts.Unread != "" || facts.Examined != 3 || len(facts.Reused) != 1 || !strings.Contains(facts.Reused[0], "moved read 2 ") {
		t.Errorf("the moves facts are %+v, want reads 2, 3 and 4 examined and read 2's reused no alone", facts)
	}

	window.Steps[0].StoredAt = time.Time{}
	window.Reads = []historyRead{
		historyMovedRead(1, historyReadMoved, t0.Add(10*time.Second), sha["F1"], "other_commit", sha["M"]),
		historyMovedRead(2, historyReadMoved, t0.Add(31*time.Second), sha["F1"], "other_commit", sha["M"]),
	}
	if facts := historyMovesOf(plan, window); facts.Examined != 1 || len(facts.Reused) != 1 || !strings.Contains(facts.Reused[0], "moved read 2 ") {
		t.Errorf("a move with no stored time gave %+v, want it to count 30 s after its push: read 2 alone", facts)
	}

	window.Moves = append(window.Moves, githubfake.MoveRecord{Repository: "acme/widgets", Branch: "main", Tip: sha["T0"], At: t0.Add(time.Minute)})
	window.Steps = append(window.Steps, historyStepRun{Kind: historyStepForced, Repo: "acme/widgets", Branch: "main", Tip: sha["T0"], StoredAt: t0.Add(time.Minute)})
	window.Reads = []historyRead{historyMovedRead(1, historyReadStale, t0.Add(2*time.Minute), sha["F1"], "other_commit", sha["M"])}
	if facts := historyMovesOf(plan, window); facts.Examined != 1 || len(facts.Reused) != 0 {
		t.Errorf("a forced move that dropped F1 gave %+v, want F1's other_commit kept", facts)
	}

	if facts := historyMovesOf(plan, &historyWindowRecord{}); facts.Unread == "" {
		t.Errorf("a window with no move gave %+v, want it unread", facts)
	}
}

// The moves line fails on a reused no and is unmeasured where no read came after a pushed move.
func TestTheMovesLineFailsAReusedNo(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Moves = historyMovesFacts{Examined: 3, Reused: []string{"moved read 2 of FED-1: result r-2 stands other_commit"}}
	wantHistoryState(t, historyMeasuresOf(h), "results.moves.no_reused", measureFail, "a reused no")
	h.Moves = historyMovesFacts{}
	wantHistoryState(t, historyMeasuresOf(h), "results.moves.no_reused", measureUnmeasured, "no read after a move")
}

// Under the results history part each results route's p95, p99 and 5xx rate are gated, also with
// no results route in the mix, and a route that served nothing is unmeasured; results.github_requests_per_read
// is reported, since a GET may send a required fixed-commit comparison. A run without the part
// keeps each route's p95 and p99 reported and the per-read line gated.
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
	plan.Heads = []historyHead{{Repo: "acme/widgets", SHA: histWhole, IssueKey: "FED-1", Class: historyClassFed, Whole: true}, {Repo: "acme/widgets", SHA: sha["X"], Class: historyClassLeftOut}}
	plan.Watches = []githubfake.Rule{{ID: "watch-left"}}
	plan.Prewindow.Results = []historyResult{{Issue: "STALE-1", Commit: histStale, Kind: historyResultStaleNo}}
	plan.Window = []historyStep{{Kind: historyStepForced, Rule: &githubfake.Rule{ID: "refuse-forced", Status: 502, Times: 1}},
		{Kind: historyStepResult, Result: &historyResult{Issue: "REF-1", Kind: historyResultRefusedWrite, Refuse: &githubfake.Rule{ID: "refuse-write", Status: 502}}}}
	writeJudgeStepJSON(t, dir, resultsHistoryPlanFile, plan)
	h := goodHistory()
	writeJudgeStepJSON(t, dir, resultsHistoryFeedFile, h.Feed)
	h.Window.Reads[0].Answer = &historyRouteAnswer{Status: 200, Checks: histChecks("FED-1", "at_basis")}
	writeJudgeStepJSON(t, dir, resultsHistoryWindowFile, h.Window)
	writeJudgeStepJSON(t, dir, resultsHistoryFillFile, h.Fill)
	writeJudgeStepJSON(t, dir, historyUnreadFile, historyUnreadRecord{Label: "head", FailedBy: map[string][]string{"commit_holds_unread": {"g2"}}})
	for _, label := range []string{historyCaptureBefore, historyCaptureHead, historyCaptureMain} {
		writeJudgeStepJSON(t, dir, fmt.Sprintf("results-history-answers-%s.json", label), h.Answers[label])
	}
}

func historyAccessLogLine(route, path, agent, extra string) string {
	return fmt.Sprintf(`time=2026-12-01T12:10:00.000Z level=INFO msg="dispatch: request" method=GET route=%s path=%s caller_kind=personal-token caller=alice host=h:8766 address=192.0.2.1 peer=192.0.2.1 user_agent=%s status=200 elapsed_ms=12 bytes=900 db_ms=2 db_calls=3 db_wait_ms=0 roster_wait_ms=0 %s`,
		route, path, agent, extra)
}

// judge-input keeps the history's records and reads Dispatch's logs: each history read's access
// line by its User-Agent with github_calls and log_id, a cause line's log id marking its read, and
// over every results GET line of the build under test the lines that sent other than comparisons
// (a missing github_comparison_calls read as 0) and the log ids an unread fact's failed_by names,
// each request once though two logs hold its line;
// main's log and main's capture reads are not the build under test. The window's complete reads
// keep no answer.
func TestJudgeInputReadsTheResultsHistoryPart(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	historyStepFiles(t, dir)
	lines := []string{
		historyAccessLogLine(resultsV1, "/api/v1/issues/FED-1/results", "loadgen-results-history/complete/1", "github_calls=0 github_comparison_calls=0 log_id=g1"),
		historyAccessLogLine(resultsV2, "/api/v2/issues/FED-1/checks", "loadgen-results-history/complete/2", "github_calls=2 github_comparison_calls=2 log_id=g2"),
		historyAccessLogLine(resultsV1, "/api/v1/issues/FED-1/results", "dispatch/1.0", "github_calls=1 log_id=g3"),
		`time=2026-12-01T12:10:00.000Z level=INFO msg="dispatch: a results read could not learn a fact its answer rests on" log_id=g4 fact=merge_state`,
		historyAccessLogLine(resultsV1, "/api/v1/issues/LEFT-1/results", "loadgen-results-history/withheld/6", "github_calls=0 log_id=g4"),
		historyAccessLogLine(resultsV1, "/api/v1/issues/FED-1/results", "loadgen-results-history/capture-main/1", "github_calls=5 log_id=g5"),
		historyAccessLogLine("/api/v1/issues/{key}", "/api/v1/issues/FED-1", "loadgen-results-history/complete/9", "github_calls=4"),
	}
	if err := os.WriteFile(filepath.Join(dir, "results-history-dispatch-head.log"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mainLog := historyAccessLogLine(resultsV1, "/api/v1/issues/FED-1/results", "dispatch/1.0", "github_calls=7 log_id=g6") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "results-history-dispatch-main.log"), []byte(mainLog), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "results-history-dispatch-before.log"), []byte(lines[2]+"\n"+lines[1]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	j := readAssembledInput(t, dir)
	h := j.ResultsHistory
	if h == nil || h.Unread != "" {
		t.Fatalf("judge-input kept the results history as %+v, want it read", h)
	}
	if !slices.Equal(h.Whole, []string{histWhole}) || !slices.Equal(h.Watches, []string{"watch-left"}) || !slices.Equal(h.Refusals, []string{"refuse-forced", "refuse-write"}) ||
		h.Stale == nil || h.Stale.Commit != histStale || len(h.Answers) != 3 || h.Fill == nil || h.Facts == nil {
		t.Errorf("judge-input kept %+v, want the plan's whole head, watch, refusal rules and stale result, three captures, the fill and the unread facts", h)
	}
	if got := h.Access.Get; got.Lines != 4 || got.Differing != 1 || got.NonComparison != 1 || !strings.Contains(got.First, "dispatch/1.0") {
		t.Errorf("the results GET lines sum to %+v, want 4 lines of the build under test, 1 that sent a request no comparison", got)
	}
	if !slices.Equal(h.Access.UnreadNamed, []string{"commit_holds_unread names the log id g2 of GET /api/v2/issues/FED-1/checks at 2026-12-01T12:10:00Z"}) {
		t.Errorf("the unread facts name %v, want g2's GET alone", h.Access.UnreadNamed)
	}
	complete := h.Access.Reads["loadgen-results-history/complete/2"]
	withheld := h.Access.Reads["loadgen-results-history/withheld/6"]
	if complete.GitHubCalls == nil || *complete.GitHubCalls != 2 || complete.LogID != "g2" || complete.Cause || !withheld.Cause || h.Access.Causes != 1 {
		t.Errorf("the access lines are complete %+v and withheld %+v (causes %d), want the complete read's 2 calls and the withheld read's cause", complete, withheld, h.Access.Causes)
	}
	if _, kept := h.Access.Reads["loadgen-results-history/capture-main/1"]; kept {
		t.Error("judge-input kept main's capture read as the build under test's")
	}
	for _, r := range h.Window.Reads {
		if (r.Class == historyReadComplete) == (r.Answer != nil) {
			t.Errorf("window read %d (%s) keeps answer %v, want none for a complete read and each stale and left-out read's", r.ID, r.Class, r.Answer)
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
	ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: goodHistoryDelta()}, ResultsHistory: j.ResultsHistory})
	for _, id := range append(slices.Clone(historyGatedLines[7:]), "results.history.counts") {
		if m := wantHistoryState(t, ms, id, measureUnmeasured, "a declared part with no file"); !strings.Contains(m.Reason, resultsHistoryPlanFile) {
			t.Errorf("%s names %q, want the missing plan", id, m.Reason)
		}
	}

	orphan := judgeInputFixture(t)
	writeJudgeStepJSON(t, orphan, resultsHistoryFeedFile, goodHistory().Feed)
	j = readAssembledInput(t, orphan)
	if j.ResultsHistory == nil || !strings.Contains(j.ResultsHistory.Unread, "no "+resultsHistoryPlanFile) {
		t.Errorf("a step with a feed record and no plan kept %+v, want it unread naming the plan", j.ResultsHistory)
	}
}
