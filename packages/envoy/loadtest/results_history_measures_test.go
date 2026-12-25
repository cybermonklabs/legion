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
	histF1       = historySHA(1)
	histMerge    = historySHA(2)
	histWhole    = historySHA(3)
	histStale    = historySHA(4)
	histRefus    = historySHA(5)
	histLeft     = historySHA(6)
	histTip      = historySHA(7)
	histLate0    = historySHA(8)
	histLate1    = historySHA(9)
	histForced   = historySHA(20)
	histOwn1     = historySHA(21)
	histSide     = historySHA(22)
	histSideTip  = historySHA(23)
	histRefMerge = historySHA(24)
	histAt       = time.Date(2026, 12, 1, 12, 10, 0, 0, time.UTC)
)

const histTokenClass = "POST /app/installations/{installation_id}/access_tokens"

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
	case "LATE-1":
		late := histAfter("r-late", histLate0, "at_basis", "")
		late.Results = append(late.Results, historyStanding{ID: "r-own1", Commit: histOwn1, Answer: fedAnswer})
		return []historyCheck{late}
	case "SIDE-1":
		return []historyCheck{histAfter("r-side", histSide, "other_commit", "")}
	}
	return []historyCheck{histAfter("r-ref", histRefus, "at_basis", "")}
}

var histIssues = []historyIssue{
	{Key: "FED-1", Class: historyClassFed, Repo: "acme/widgets", Pulls: []int{7}, Complete: true, Moved: true, Capture: true},
	{Key: "FILL-1", Class: historyClassFill, Repo: "acme/widgets", Capture: true},
	{Key: "LEFT-1", Class: historyClassLeftOut, Repo: "acme/widgets", Pulls: []int{9}, Withheld: true, Written: true, Capture: true},
	{Key: "STALE-1", Class: historyClassFed, Repo: "acme/widgets", Stale: true, Capture: true},
	{Key: "REF-1", Class: historyClassFed, Repo: "acme/widgets", Capture: true},
	{Key: "LATE-1", Class: historyClassFed, Repo: "acme/widgets", Moved: true, Capture: true},
	{Key: "SIDE-1", Class: historyClassFed, Repo: "acme/widgets", Capture: true},
}

var histIssueCommits = map[string][]string{
	"FED-1": {histF1, histMerge, histWhole}, "FILL-1": {histF1}, "LEFT-1": {histLeft}, "STALE-1": {histStale},
	"REF-1": {histRefus, histRefMerge}, "LATE-1": {histLate0, histOwn1}, "SIDE-1": {histSide},
}

var histUnreadSchema = map[string]string{
	"commit_holds_unread":         "(repo text, commit_sha text, merge_sha text, failed_by text)",
	"branch_commit_reads":         "(repo text, branch text, commit_sha text, on_branch boolean, compared_tip text, unread_reason text, failed_by text)",
	"repository_default_branches": "(repo text, branch text, failed_by text)",
	"commit_pull_coverage":        "(repo text, commit_sha text, failed_by text)",
	"pull_request_merge_unread":   "(repo text, number int, failed_by text)",
}

var histUnreadHomes = sortedKeys(histUnreadSchema)

func histCapture(label, fedAnswer string) historyAnswers {
	a := historyAnswers{Schema: 1, Label: label, At: histAt}
	var id, seq int64
	for _, issue := range histIssues {
		ia := historyIssueAnswers{Key: issue.Key, Class: issue.Class, Routes: map[string]historyRouteAnswer{}}
		for _, route := range []string{historyRouteV1, historyRouteV2} {
			id++
			ia.Routes[route] = historyRouteAnswer{Status: 200, Checks: histChecks(issue.Key, fedAnswer)}
			for k := int64(1); k <= 3; k++ {
				a.Requests = append(a.Requests, githubfake.RequestRecord{Seq: seq + k, At: histAt, Class: histTokenClass,
					Path: "/app/installations/1/access_tokens", Dependency: githubfake.DependencyToken})
			}
			a.Reads = append(a.Reads, historyRead{ID: id, Class: historyReadCapture, Route: route, Issue: issue.Key, At: histAt, Status: 200,
				Serial: &historySerial{Start: histAt, End: histAt.Add(100 * time.Millisecond), Bracket: 250 * time.Millisecond,
					BeforeFrom: seq, From: seq + 1, To: seq + 2, AfterTo: seq + 3}})
			seq += 3
		}
		a.Issues = append(a.Issues, ia)
	}
	return a
}

func histSpanRow(a historyAnswers, read int, part string, row githubfake.RequestRecord) {
	s := a.Reads[read].Serial
	row.Seq = map[string]int64{"before": s.From, "span": s.To, "after": s.AfterTo}[part]
	i := slices.IndexFunc(a.Requests, func(r githubfake.RequestRecord) bool { return r.Seq == row.Seq })
	a.Requests[i] = row
}

func histRequest(dependency, class, path, repo string, commits []string, pulls []int) githubfake.RequestRecord {
	return githubfake.RequestRecord{At: histAt, Class: class, Path: path, Dependency: dependency, Repository: repo, Commits: commits, Pulls: pulls}
}

func histStaleAnswer(answer, reason string) *historyRouteAnswer {
	return &historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-stale", histStale, answer, reason)}}
}

func histState(stored bool) *historyStaleState {
	if !stored {
		return &historyStaleState{At: histAt, Tip: histTip, Row: true, UnreadReason: "read_bound"}
	}
	return &historyStaleState{At: histAt, Tip: histTip, Row: true, OnBranch: new(false), ComparedTip: histTip}
}

func histUnreadFacts(label string, named map[string][]string) *historyUnreadRecord {
	rec := &historyUnreadRecord{Label: label, FailedBy: map[string][]string{}}
	for _, home := range histUnreadHomes {
		rec.FailedBy[home] = append([]string{}, named[home]...)
	}
	return rec
}

func histRead(id int64, class, route, issue string, at time.Time, answer *historyRouteAnswer) historyRead {
	r := historyRead{ID: id, Class: class, Route: route, Issue: issue, At: at, Status: 200, Answer: answer}
	if answer != nil {
		r.NotKnown, _ = notKnownOf(*answer)
	}
	return r
}

func goodHistory() *resultsHistoryInput {
	answer := func(issue, fedAnswer string) *historyRouteAnswer {
		return &historyRouteAnswer{Status: 200, Checks: histChecks(issue, fedAnswer)}
	}
	h := &resultsHistoryInput{
		Counts: historyPlanCounts{SeededHeads: 6, WholeHeads: 4, Runs: 9, Events: map[string]int{"pull_request": 3, "push": 2},
			FillHeads: 1, LeftOutHeads: 1, BranchMoves: 4, LatePushes: 2},
		Issues:     slices.Clone(histIssues),
		LeftOut:    historyLeftOut{Rule: "heads merged over 30 days ago or closed unmerged, on closed issues with no explicit link", Issues: 1, Eligible: 2},
		Withheld:   map[string][]string{"LEFT-1": {histLeft}},
		Written:    []string{"LEFT-1"},
		Names:      map[string]historyIssueNames{},
		CISubjects: []historyCISubject{{Issue: "FED-1", Check: "ci", Repo: "acme/widgets", SHA: histWhole}},
		CIExcluded: []historyCIExcluded{{Repo: "acme/widgets", SHA: historySHA(30), Number: 12, Reason: "no_linked_issue"}},
		Watches:    []string{"watch-left"},
		Refusals:   []string{"refuse-forced", "refuse-write"},
		Carried:    []historyResult{{Issue: "FED-1", Commit: histF1, Kind: historyResultOffBranch, Carried: histTip}},
		Stale:      []historyResult{{Issue: "STALE-1", Commit: histStale, Kind: historyResultStaleNo}},
		StaleTip:   historyStaleTip{Repo: "acme/widgets", Branch: "main", Tip: histTip, StoredAt: histAt.Add(-time.Second), Until: histAt.Add(20 * time.Second)},
		Moves: []historyMoveFact{
			{Repo: "acme/widgets", Branch: "main", Tip: histTip, Kind: historyStepPush, Default: true, Issues: []string{"FED-1"},
				Own:     &historyResult{Issue: "FED-1", Commit: histF1, Merge: histMerge, Kind: historyResultMoveOwn},
				TakenAt: histAt.Add(-2 * time.Second), StoredAt: histAt.Add(-time.Second), Until: histAt.Add(20 * time.Second)},
			{Repo: "acme/widgets", Branch: "release", Tip: histSideTip, Kind: historyStepBasePush,
				Own:     &historyResult{Issue: "SIDE-1", Commit: histSide, Merge: historySHA(25), Kind: historyResultSideOwn},
				TakenAt: histAt.Add(5 * time.Second), StoredAt: histAt.Add(6 * time.Second)},
			{Repo: "acme/widgets", Branch: "main", Tip: histLate0, Kind: historyStepLatePush, Default: true, Issues: []string{"LATE-1"},
				TakenAt: histAt.Add(27 * time.Second), Until: histAt.Add(28 * time.Second), LateRedelivery: true},
			{Repo: "acme/widgets", Branch: "main", Tip: histLate1, Kind: historyStepLatePush, Default: true, Issues: []string{"LATE-1"},
				Own:     &historyResult{Issue: "LATE-1", Commit: histOwn1, Merge: historySHA(26), Kind: historyResultMoveOwn},
				TakenAt: histAt.Add(28 * time.Second), StoredAt: histAt.Add(29 * time.Second)},
		},
		Late:         &historyResult{Issue: "LATE-1", Commit: histLate0, Kind: historyResultLatePush},
		SideNotMoved: []historySideBase{{Repo: "acme/widgets", Base: "develop", Reason: "no_merged_pull"}},
		Feed: &historyFeedRecord{Deliveries: map[string]historySent{"pull_request": {Sent: 3, Answered: map[string]int{"202": 3}}},
			Written: []string{"LEFT-1"},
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
				{ID: 3, Class: historyReadStale, Route: historyRouteV1, Issue: "STALE-1", At: histAt, Status: 200, NotKnown: 1, Answer: histStaleAnswer("unknown", "not_recorded"),
					StateBefore: histState(false), StateAfter: histState(false)},
				{ID: 4, Class: historyReadStale, Route: historyRouteV2, Issue: "STALE-1", At: histAt.Add(5 * time.Second), Status: 200, NotKnown: 1, Answer: histStaleAnswer("unknown", "not_recorded"),
					StateBefore: histState(false), StateAfter: histState(false)},
				{ID: 5, Class: historyReadStale, Route: historyRouteV1, Issue: "STALE-1", At: histAt.Add(10 * time.Second), Status: 200, Answer: histStaleAnswer("other_commit", ""),
					StateBefore: histState(true), StateAfter: histState(true)},
				histRead(6, historyReadWithheld, historyRouteV1, "LEFT-1", histAt, answer("LEFT-1", "")),
				histRead(7, historyReadMoved, historyRouteV1, "FED-1", histAt, answer("FED-1", "at_basis")),
				histRead(8, historyReadMoved, historyRouteV2, "FED-1", histAt, answer("FED-1", "at_basis")),
				histRead(9, historyReadSide, historyRouteV1, "SIDE-1", histAt.Add(10*time.Second), answer("SIDE-1", "")),
				histRead(10, historyReadSide, historyRouteV2, "SIDE-1", histAt.Add(10*time.Second), answer("SIDE-1", "")),
				histRead(11, historyReadMoved, historyRouteV1, "LATE-1", histAt.Add(40*time.Second), answer("LATE-1", "at_basis")),
				histRead(12, historyReadMoved, historyRouteV2, "LATE-1", histAt.Add(40*time.Second), answer("LATE-1", "at_basis")),
			},
			Rules: map[string]githubfake.RuleCounts{"refuse-forced": {Matched: 2, Refused: 1}, "refuse-write": {Matched: 2, Refused: 1}, "watch-left": {}},
			Moves: []githubfake.MoveRecord{{Repository: "acme/widgets", Branch: "main", Tip: histTip, At: histAt.Add(-2 * time.Second)},
				{Repository: "acme/widgets", Branch: "release", Tip: histSideTip, At: histAt.Add(5 * time.Second)},
				{Repository: "acme/widgets", Branch: "main", Tip: histLate0, At: histAt.Add(27 * time.Second)},
				{Repository: "acme/widgets", Branch: "main", Tip: histLate1, At: histAt.Add(28 * time.Second)}},
			LatePush: &historyLatePush{Repo: "acme/widgets", Branch: "main", Before: histForced, After: histLate0, DeliveredAt: histAt.Add(31 * time.Second), Answer: "202",
				Tips: []historyTipReading{{At: histAt.Add(32 * time.Second), Tip: histLate1}, {At: histAt.Add(33 * time.Second), Tip: histLate1}}},
			Requests: []githubfake.RequestRecord{
				{Seq: 1, At: histAt.Add(100 * time.Millisecond), Class: historyCompareClass, Path: "/repos/acme/widgets/compare/" + histRefus + "..." + histRefMerge,
					Query: "per_page=1&page=2", Dependency: githubfake.DependencyFixedComparison, Repository: "acme/widgets", Commits: []string{histRefus, histRefMerge}},
				{Seq: 2, At: histAt.Add(31500 * time.Millisecond), Class: historyCompareClass, Path: "/repos/acme/widgets/compare/" + histForced + "..." + histLate0,
					Dependency: githubfake.DependencyComparisonOtherPage, Repository: "acme/widgets", Commits: []string{histForced, histLate0}},
			},
			Skew: []historySkew{{Source: "fake", Sent: histAt, Answered: histAt.Add(10 * time.Millisecond), Date: histAt},
				{Source: "dispatch", Sent: histAt, Answered: histAt.Add(10 * time.Millisecond), Date: histAt}},
		},
		Fill: &historyFill{Placement: "before-window", Started: histAt.Add(-20 * time.Minute), Ended: histAt.Add(-5 * time.Minute), Exit: new(0), LastLine: "results-fill: filled 2 heads"},
		Answers: map[string]historyAnswers{
			historyCaptureBefore: histCapture(historyCaptureBefore, "other_commit"),
			historyCaptureHead:   histCapture(historyCaptureHead, "at_basis"),
			historyCaptureMain:   histCapture(historyCaptureMain, "at_basis"),
		},
		Facts: histUnreadFacts(historyCaptureHead, map[string][]string{"commit_holds_unread": {"log-elsewhere"}}),
		Access: historyAccess{Files: []string{"final-metrics-a.log"}, Reads: map[string]historyAccessLine{},
			Get: historyGetSends{Lines: 20, Routes: map[string]int{historyRouteV1: 10, historyRouteV2: 10}, InWindow: 20,
				Claims: []historyGetClaim{{Issue: "REF-1", Route: historyRouteV1, Start: histAt, End: histAt.Add(200 * time.Millisecond), Claimed: 1}}},
			Writes: historyWriteSends{Lines: 3, Calls: 4}},
	}
	for _, issue := range histIssues {
		h.Names[issue.Key] = historyIssueNames{Repo: issue.Repo, Commits: histIssueCommits[issue.Key], Pulls: issue.Pulls}
	}
	for _, label := range []string{historyCaptureBefore, historyCaptureHead} {
		for _, r := range h.Answers[label].Reads {
			line := historyAccessLine{Route: r.Route, Status: 200, GitHubCalls: new(int64(0))}
			if r.Issue == "LEFT-1" {
				line.LogID, line.Caused, line.CauseCommits = fmt.Sprintf("log-%s-%d", label, r.ID), true, []string{histLeft}
			}
			h.Access.Reads[historyUserAgent(historyCaptureClass(label), r.ID)] = line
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

// Each gated results line cites the Verification whose check it judges, v29, and none cites the
// version it replaced.
func TestEachGatedResultsLineCitesVerificationV29(t *testing.T) {
	t.Parallel()
	cited := 0
	for _, m := range historyMeasuresOf(goodHistory()) {
		if !m.Gated || !strings.HasPrefix(m.ID, "results.") {
			continue
		}
		if !strings.Contains(m.Reason, "Verification v29") || strings.Contains(m.Reason, "v28") {
			t.Errorf("%s's reason is %q, want it citing Verification v29 and no earlier version", m.ID, m.Reason)
			continue
		}
		cited++
	}
	if cited == 0 {
		t.Fatal("no gated results line cited Verification v29")
	}
}

// The counts come from the run's records: the feed's 2 recorded writes and the refused write the
// window recorded on retry, all on fed and filled issues; the one result the plan put on a
// commit a window move carries, other_commit before and at_basis after; each refusal rule's one
// refusal and its retry; the left-out issues of the plan and the written ones the feed recorded;
// the result writes' github_calls; and the window's requests by caller.
func TestTheResultsHistoryCountsComeFromTheRecords(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	ms := historyMeasuresOf(h)
	for id, want := range map[string]float64{
		"results.history.seeded_heads": 6, "results.history.whole_heads": 4, "results.history.runs": 9, "results.history.events": 5,
		"results.history.fill_heads": 1, "results.history.left_out_heads": 1, "results.history.left_out_issues": 1, "results.history.left_out_written": float64(len(h.Feed.Written)),
		"results.history.branch_moves": float64(len(h.Window.Moves)), "results.history.late_pushes": 1,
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

// Line 1: a results GET's access line whose github_calls exceeds its github_comparison_calls
// fails, as does a request the fake's log charges to a serial capture read other than a fixed
// comparison or a token; each route needs an access line.
func TestNonComparisonSendsFailEveryOtherGitHubRequest(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Access.Get.Differing, h.Access.Get.NonComparison, h.Access.Get.First = 1, 1, "GET /api/v1/issues/FED-1/results: github_calls 1, github_comparison_calls 0"
	m := wantHistoryState(t, historyMeasuresOf(h), "results.get.non_comparison_sends", measureFail, "a line that sent a non-comparison request")
	if m.Value == nil || *m.Value != 1 || m.Basis == nil || m.Basis.AtOrBelow != int64(h.Access.Get.Lines-1) || m.Basis.Total != int64(h.Access.Get.Lines) || !strings.Contains(m.Reason, "FED-1") {
		t.Errorf("results.get.non_comparison_sends is %+v, want 1 send on 1 of %d lines, naming the line", m, h.Access.Get.Lines)
	}

	for _, c := range []struct {
		name string
		row  githubfake.RequestRecord
		want measureState
	}{
		{"a commit's pull requests of the read's head", histRequest(githubfake.DependencyCommitPulls, "GET /repos/{owner}/{repo}/commits/{sha}/pulls",
			"/repos/acme/widgets/commits/"+histWhole+"/pulls", "acme/widgets", []string{histWhole}, nil), measureFail},
		{"a comparison of the read's commits in another page shape", histRequest(githubfake.DependencyComparisonOtherPage, historyCompareClass,
			"/repos/acme/widgets/compare/"+histF1+"..."+histMerge, "acme/widgets", []string{histF1, histMerge}, nil), measureFail},
		{"a fixed comparison of the read's commits", histRequest(githubfake.DependencyFixedComparison, historyCompareClass,
			"/repos/acme/widgets/compare/"+histF1+"..."+histMerge, "acme/widgets", []string{histF1, histMerge}, nil), measurePass},
	} {
		h := goodHistory()
		histSpanRow(h.Answers[historyCaptureHead], 0, "span", c.row)
		wantHistoryState(t, historyMeasuresOf(h), "results.get.non_comparison_sends", c.want, c.name)
	}

	h = goodHistory()
	h.Access.Get.NoCalls = 3
	wantHistoryState(t, historyMeasuresOf(h), "results.get.non_comparison_sends", measureUnmeasured, "lines that write no github_calls")
	h = goodHistory()
	h.Access.Get.Routes[historyRouteV2] = 0
	wantHistoryState(t, historyMeasuresOf(h), "results.get.non_comparison_sends", measureUnmeasured, "no access line of a v2 GET")
	h.Access.Get = historyGetSends{}
	wantHistoryState(t, historyMeasuresOf(h), "results.get.non_comparison_sends", measureUnmeasured, "no results GET line")
}

// Control 3 and the serial capture's controls: a request in a serial read's span that names the
// read issue's head is charged to the read and fails its dependency's line, whatever github_calls
// Dispatch reports; a same-issue background request in a quiet bracket makes the read ambiguous,
// not charged, and more than one ambiguous read in ten leaves the lines unmeasured; a read the
// capture's log does not hold whole, or no serial read, leaves them unmeasured.
func TestGetSendsChargeOnlyRequestsNamingTheReadIssueBetweenQuietBrackets(t *testing.T) {
	t.Parallel()
	checkRuns := histRequest(githubfake.DependencyCI, "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", "/repos/acme/widgets/commits/"+histWhole+"/check-runs",
		"acme/widgets", []string{histWhole}, nil)
	h := goodHistory()
	histSpanRow(h.Answers[historyCaptureHead], 0, "span", checkRuns)
	ms := historyMeasuresOf(h)
	m := wantHistoryState(t, ms, "results.get.sends.ci", measureFail, "a read that read its head's check runs while Dispatch reported none")
	if m.Value == nil || *m.Value != 1 || !strings.Contains(m.Reason, "FED-1") {
		t.Errorf("results.get.sends.ci is %+v, want 1 charged to FED-1's read", m)
	}
	wantHistoryState(t, ms, "results.get.sends.merge_state", measurePass, "a read that read check runs alone")
	wantHistoryState(t, ms, "results.get.non_comparison_sends", measureFail, "a read that read check runs")

	h = goodHistory()
	histSpanRow(h.Answers[historyCaptureHead], 0, "span", histRequest(githubfake.DependencyCommitPulls, "GET /repos/{owner}/{repo}/pulls/{number}",
		"/repos/acme/widgets/pulls/7", "acme/widgets", nil, []int{7}))
	wantHistoryState(t, historyMeasuresOf(h), "results.get.sends.commit_pulls", measureFail, "a read of the read issue's pull request by number")

	reads := len(h.Answers[historyCaptureHead].Reads)
	for _, n := range []int{1, reads/10 + 1} {
		h = goodHistory()
		histSpanRow(h.Answers[historyCaptureHead], 0, "span", checkRuns)
		for i := range n {
			read := h.Answers[historyCaptureHead].Reads[i+1]
			bracketed := checkRuns
			bracketed.Commits = h.Names[read.Issue].Commits[:1]
			histSpanRow(h.Answers[historyCaptureHead], i+1, "before", bracketed)
		}
		ambiguous := n*10 > reads
		m := measureByID(t, historyMeasuresOf(h), "results.get.sends.default_branch")
		if (m.State == measureUnmeasured) != ambiguous {
			t.Errorf("%d of %d reads with a same-issue request in a bracket: results.get.sends.default_branch is %s (%q), want unmeasured %t", n, reads, m.State, m.Reason, ambiguous)
		}
	}

	h = goodHistory()
	h.Answers[historyCaptureHead] = func(a historyAnswers) historyAnswers { a.Requests = a.Requests[1:]; return a }(h.Answers[historyCaptureHead])
	wantHistoryState(t, historyMeasuresOf(h), "results.get.sends.ci", measureUnmeasured, "a serial read the capture's log does not hold whole")

	h = goodHistory()
	for i := range h.Answers[historyCaptureHead].Reads {
		h.Answers[historyCaptureHead].Reads[i].Serial = nil
	}
	wantHistoryState(t, historyMeasuresOf(h), "results.get.sends.ci", measureUnmeasured, "no serial read")

	h = goodHistory()
	delete(h.Answers, historyCaptureHead)
	wantHistoryState(t, historyMeasuresOf(h), "results.get.sends.ci", measureUnmeasured, "no head capture")
}

// Control 1: a results read that answers unread for an expected subject of a whole head's CI
// fails the line, on either route. A subject whose CI the answer leaves without a state is no
// answer about that head's CI: it is missing evidence, as a missing subject is, on one route
// alone as well. A plan that expects no subject leaves the line unmeasured.
func TestCIUnreadAtAWholeHeadFails(t *testing.T) {
	t.Parallel()
	for _, route := range []string{historyRouteV1, historyRouteV2} {
		h := goodHistory()
		h.Answers[historyCaptureHead].Issues[0].Routes[route] = historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-fed", histF1, "at_basis", ""), histCI("unread")}}
		m := wantHistoryState(t, historyMeasuresOf(h), "results.answers.ci_unread_whole_heads", measureFail, "a whole head's CI unread on "+route)
		if m.Value == nil || *m.Value != 1 || !strings.Contains(m.Reason, histWhole) || !strings.Contains(m.Reason, route) {
			t.Errorf("results.answers.ci_unread_whole_heads is %+v, want 1 naming the head and %s", m, route)
		}

		h = goodHistory()
		h.Answers[historyCaptureHead].Issues[0].Routes[route] = historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-fed", histF1, "at_basis", ""), histCI("")}}
		m = wantHistoryState(t, historyMeasuresOf(h), "results.answers.ci_unread_whole_heads", measureUnmeasured, "a whole head's subject with no CI state on "+route)
		if !strings.Contains(m.Reason, histWhole) || !strings.Contains(m.Reason, route) {
			t.Errorf("results.answers.ci_unread_whole_heads is %+v, want it naming the subject at %s on %s", m, histWhole, route)
		}
	}
	h := goodHistory()
	h.CISubjects = nil
	wantHistoryState(t, historyMeasuresOf(h), "results.answers.ci_unread_whole_heads", measureUnmeasured, "no expected subject")
	h = goodHistory()
	h.Answers[historyCaptureHead].Issues[0].Routes[historyRouteV2] = historyRouteAnswer{Status: 200, ParseError: "the answer holds neither checks nor items", Checks: []historyCheck{}}
	wantHistoryState(t, historyMeasuresOf(h), "results.answers.ci_unread_whole_heads", measureUnmeasured, "an unparseable v2 answer of the whole head's issue")
}

// Controls 4, 5 and 6: a fed or filled issue whose head answer differs from main's fails the
// line; a left-out issue is not compared; an unparseable answer is missing evidence; without a
// main capture the line is unmeasured.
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
	h.Answers[historyCaptureMain].Issues[0].Routes[historyRouteV1] = historyRouteAnswer{Status: 200, ParseError: "the answer is no results read", Checks: []historyCheck{}}
	wantHistoryState(t, historyMeasuresOf(h), "results.answers.differ_from_main", measureUnmeasured, "an unparseable main answer")

	h = goodHistory()
	delete(h.Answers, historyCaptureMain)
	wantHistoryState(t, historyMeasuresOf(h), "results.answers.differ_from_main", measureUnmeasured, "no main capture")
}

// The stale no, judged from the stale push's stored tip until the next move reaches the fake: a
// read with no stored answer at one tip before and after it answers unknown, with the reason the
// copy's unread row carries (not_recorded for intake's read bound, read_failed for a refused
// read of GitHub), and sends nothing; the first read once the answer is stored answers as main
// does; a result still unstored at the end fails. Unsettled reads and reads after the interval
// are not judged; a failed reference or no recorded state leaves the line unmeasured.
func TestTheStaleNoLineFailsEachBreach(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		fault func(h *resultsHistoryInput)
		want  measureState
	}{
		{"an unstored read that answered a reason its state does not give", func(h *resultsHistoryInput) {
			h.Window.Reads[2].Answer = histStaleAnswer("unknown", "repository_unreadable")
		}, measureFail},
		{"an unstored read that answered known", func(h *resultsHistoryInput) { h.Window.Reads[3].Answer = histStaleAnswer("other_commit", "") }, measureFail},
		{"an unstored read that sent a request", func(h *resultsHistoryInput) {
			h.Access.Reads["loadgen-results-history/stale/4"] = historyAccessLine{Status: 200, GitHubCalls: new(int64(1))}
		}, measureFail},
		{"the first stored answer unlike main's", func(h *resultsHistoryInput) { h.Window.Reads[4].Answer = histStaleAnswer("at_basis", "") }, measureFail},
		{"a result never restored", func(h *resultsHistoryInput) {
			h.Window.Reads[4].StateBefore, h.Window.Reads[4].StateAfter = histState(false), histState(false)
		}, measureFail},
		{"an unsettled read that answered known", func(h *resultsHistoryInput) {
			h.Window.Reads[3].Answer, h.Window.Reads[3].StateAfter = histStaleAnswer("other_commit", ""), histState(true)
		}, measurePass},
		{"a read after the next move that answered unknown again", func(h *resultsHistoryInput) {
			late := h.Window.Reads[3]
			late.ID, late.At = 13, h.StaleTip.Until.Add(time.Second)
			h.Window.Reads = append(h.Window.Reads, late)
		}, measurePass},
		{"a stored state read that failed", func(h *resultsHistoryInput) {
			h.Window.Reads[4].StateAfter = &historyStaleState{At: histAt, Error: "connection refused"}
		}, measureUnmeasured},
		{"the reference read failed", func(h *resultsHistoryInput) {
			h.Answers[historyCaptureMain].Issues[3].Routes[historyRouteV1] = historyRouteAnswer{Status: 503, Checks: []historyCheck{}}
		}, measureUnmeasured},
		{"no recorded state", func(h *resultsHistoryInput) {
			for i := range h.Window.Reads {
				h.Window.Reads[i].StateBefore, h.Window.Reads[i].StateAfter = nil, nil
			}
		}, measureUnmeasured},
		{"no unstored read", func(h *resultsHistoryInput) { h.Window.Reads = slices.Delete(h.Window.Reads, 2, 4) }, measureUnmeasured},
		{"an unstored read with no access line", func(h *resultsHistoryInput) { delete(h.Access.Reads, "loadgen-results-history/stale/3") }, measureUnmeasured},
		{"branch_tips never named the tip", func(h *resultsHistoryInput) { h.StaleTip.StoredAt = time.Time{} }, measureUnmeasured},
		{"no stale no planned", func(h *resultsHistoryInput) { h.Stale = nil }, measureUnmeasured},
	} {
		h := goodHistory()
		c.fault(h)
		m := wantHistoryState(t, historyMeasuresOf(h), "results.stale_no", c.want, c.name)
		if c.name == "a result never restored" && !strings.Contains(m.Reason, h.StaleTip.Until.Sub(h.StaleTip.StoredAt).String()) {
			t.Errorf("results.stale_no names %q, want the interval's length", m.Reason)
		}
	}
}

// A read with no stored answer must answer unknown with the reason its own stored state gives,
// read in the copy's order: an unread row names its reason though it carries no on-branch
// answer (a read_bound row not_recorded, a read_failed row read_failed), and a row that is not
// unread but holds no answer at the tip (no row at all, no on-branch answer, a comparison
// against another tip) answers not_recorded. A read answering another of those reasons fails,
// and readings that disagree on the reason leave the read unsettled, reported, not judged.
func TestTheStaleNoTakesTheReasonItsStoredStateGives(t *testing.T) {
	t.Parallel()
	row := func(unread, comparedTip string, onBranch *bool) *historyStaleState {
		return &historyStaleState{At: histAt, Tip: histTip, Row: true, OnBranch: onBranch, ComparedTip: comparedTip, UnreadReason: unread}
	}
	for _, c := range []struct {
		name           string
		before, after  *historyStaleState
		answer, reason string
		want           measureState
	}{
		{"no row at all", &historyStaleState{At: histAt, Tip: histTip}, &historyStaleState{At: histAt, Tip: histTip}, "unknown", "not_recorded", measurePass},
		{"intake's read bound", row("read_bound", histTip, nil), row("read_bound", histTip, nil), "unknown", "not_recorded", measurePass},
		{"a failed read of GitHub", row("read_failed", histTip, nil), row("read_failed", histTip, nil), "unknown", "read_failed", measurePass},
		{"a failed read answered not_recorded", row("read_failed", histTip, nil), row("read_failed", histTip, nil), "unknown", "not_recorded", measureFail},
		{"a read bound answered read_failed", row("read_bound", histTip, nil), row("read_bound", histTip, nil), "unknown", "read_failed", measureFail},
		{"a row compared against another tip", row("", histF1, new(false)), row("", histF1, new(false)), "unknown", "not_recorded", measurePass},
		{"a row with no on-branch answer", row("", histTip, nil), row("", histTip, nil), "unknown", "not_recorded", measurePass},
		{"a row holding the answer, answered unknown", row("", histTip, new(false)), row("", histTip, new(false)), "unknown", "not_recorded", measureFail},
		{"readings that disagree on the reason", row("read_bound", histTip, nil), row("read_failed", histTip, nil), "unknown", "not_recorded", measurePass},
	} {
		h := goodHistory()
		h.Window.Reads[2].StateBefore, h.Window.Reads[2].StateAfter = c.before, c.after
		h.Window.Reads[2].Answer = histStaleAnswer(c.answer, c.reason)
		wantHistoryState(t, historyMeasuresOf(h), "results.stale_no", c.want, c.name)
	}
}

// The fake's log is bounded: it holds every comparison, whatever its age, and drops the oldest
// requests of the other classes, counting them since it started. A drop costs the census and
// the late-push control nothing, which both say in their reason. For the serial charging, what
// decides is the sequence census of each read's own span, not that lifetime count: a span whose
// sequences run unbroken lost nothing and is charged, though the fake dropped much earlier and
// though the span holds comparisons alone or no other class at all; a span missing a sequence
// lost a row the charging would have read, and leaves the per-dependency lines unmeasured
// naming the gap.
func TestTheChargedReadsFollowTheirSpansSequencesNotTheFakesDropCount(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Window.RequestsDropped = 4
	ms := historyMeasuresOf(h)
	for _, id := range []string{"results.get.comparison_census", "results.moves.late_push"} {
		m := wantHistoryState(t, ms, id, measurePass, "the fake dropped requests of other classes")
		if !strings.Contains(m.Reason, "dropped 4 requests") || !strings.Contains(m.Reason, "every comparison") {
			t.Errorf("%s is %+v, want it naming the 4 dropped requests and the comparisons the fake keeps", id, m)
		}
	}
	wantHistoryState(t, ms, "results.get.sends.ci", measurePass, "a drop the capture's own spans do not show")

	h = goodHistory()
	head := h.Answers[historyCaptureHead]
	head.RequestsDropped = 40_000
	for i := range head.Requests {
		head.Requests[i].Class = historyCompareClass
	}
	h.Answers[historyCaptureHead] = head
	wantHistoryState(t, historyMeasuresOf(h), "results.get.sends.ci", measurePass, "spans of comparisons alone after an older drop")

	h = goodHistory()
	head = h.Answers[historyCaptureHead]
	head.RequestsDropped = 40_000
	head.Requests[0].Class = historyCompareClass
	h.Answers[historyCaptureHead] = head
	wantHistoryState(t, historyMeasuresOf(h), "results.get.sends.ci", measurePass, "a span whose first row is the retained comparison")

	h = goodHistory()
	head = h.Answers[historyCaptureHead]
	head.RequestsDropped = 40_000
	span := *h.Answers[historyCaptureHead].Reads[0].Serial
	head.Requests = slices.Delete(slices.Clone(head.Requests), 1, 2)
	h.Answers[historyCaptureHead] = head
	m := wantHistoryState(t, historyMeasuresOf(h), "results.get.sends.ci", measureUnmeasured, "a span missing one of its sequences")
	if !strings.Contains(m.Reason, "1 of them gone") || !strings.Contains(m.Reason, fmt.Sprintf("requests %d to %d", span.BeforeFrom+1, span.AfterTo)) {
		t.Errorf("results.get.sends.ci is %+v, want it naming the one row gone from the span of the fake's requests %d to %d", m, span.BeforeFrom+1, span.AfterTo)
	}
}

// Line 3: every answer of the written issue is not known with a cause line naming a commit of its
// head; every read of a left-out issue sends nothing; no watch of a withheld fact matched; no
// unread fact's failed_by names a results GET; and the run wrote its issue. The line is
// unmeasured where the record or a watch cannot be read whole.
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
		{"the written issue answered known", func(h *resultsHistoryInput) {
			h.Window.Reads[5].NotKnown, h.Window.Reads[5].Answer = 0, &historyRouteAnswer{Status: 200, Checks: []historyCheck{{BlockID: "after", PassAnswer: "no"}}}
		}, measureFail},
		{"the written issue answered known in the head capture", func(h *resultsHistoryInput) {
			h.Answers[historyCaptureHead].Issues[2].Routes[historyRouteV2] = historyRouteAnswer{Status: 200, Checks: []historyCheck{{BlockID: "after", PassAnswer: "no"}}}
		}, measureFail},
		{"a left-out read that sent a request", func(h *resultsHistoryInput) {
			line := h.Access.Reads["loadgen-results-history/withheld/6"]
			line.GitHubCalls = new(int64(1))
			h.Access.Reads["loadgen-results-history/withheld/6"] = line
		}, measureFail},
		{"no written issue in the plan", func(h *resultsHistoryInput) {
			h.Written, h.WrittenWhy = nil, "the copy holds no project to write it in"
		}, measureFail},
		{"the write failed", func(h *resultsHistoryInput) {
			h.Feed.Written, h.Feed.WrittenError = nil, "insert into issues: permission denied"
		}, measureFail},
		{"no write of the written issue recorded", func(h *resultsHistoryInput) { h.Feed.Written = nil }, measureFail},
		{"a watch matched outside every left-out read", func(h *resultsHistoryInput) { h.Window.Rules["watch-left"] = githubfake.RuleCounts{Matched: 1} }, measureFail},
		{"an unread row names a GET", func(h *resultsHistoryInput) {
			h.Access.UnreadNamed = []string{"commit_holds_unread names the log id log-g of GET /api/v1/issues/LEFT-1/results"}
		}, measureFail},
		{"a left-out read with no access line", func(h *resultsHistoryInput) { delete(h.Access.Reads, "loadgen-results-history/withheld/6") }, measureUnmeasured},
		{"no unread facts", func(h *resultsHistoryInput) { h.Facts = nil }, measureUnmeasured},
		{"main's unread facts", func(h *resultsHistoryInput) { h.Facts.Label = historyCaptureMain }, measureUnmeasured},
		{"a home the capture did not read", func(h *resultsHistoryInput) { delete(h.Facts.FailedBy, histUnreadHomes[0]) }, measureUnmeasured},
		{"a watch the fake does not report", func(h *resultsHistoryInput) { delete(h.Window.Rules, "watch-left") }, measureUnmeasured},
		{"a plan with no watch", func(h *resultsHistoryInput) { h.Watches = nil }, measureUnmeasured},
		{"no read of the written issue", func(h *resultsHistoryInput) {
			h.Window.Reads = slices.DeleteFunc(h.Window.Reads, func(r historyRead) bool { return r.Class == historyReadWithheld })
			for _, label := range []string{historyCaptureBefore, historyCaptureHead} {
				a := h.Answers[label]
				a.Reads = slices.DeleteFunc(a.Reads, func(r historyRead) bool { return r.Issue == "LEFT-1" })
				h.Answers[label] = a
			}
		}, measureUnmeasured},
	} {
		h := goodHistory()
		c.fault(h)
		wantHistoryState(t, historyMeasuresOf(h), "results.withheld", c.want, c.name)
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
		{"main's read failed", func(h *resultsHistoryInput) {
			h.Answers[historyCaptureMain].Issues[4].Routes[historyRouteV1] = historyRouteAnswer{Status: 0, Checks: []historyCheck{}}
		}, measureUnmeasured},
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

// Line 5, default-branch moves: each is judged by its own result alone, between Dispatch's store
// of its tip and the next move reaching the fake: an own result that answers off the branch then
// fails; one that was not no before the move, or that no read of each route saw, leaves the line
// unmeasured; reads between the fake's move and the store, and after the next move, are not
// judged; the planned late redelivery, which the plan gives no result of its own, is excluded.
func TestTheMovesLineJudgesEachDefaultMoveByItsOwnResult(t *testing.T) {
	t.Parallel()
	offBranch := func(id int64, route string, at time.Time) historyRead {
		return histRead(id, historyReadMoved, route, "FED-1", at, &historyRouteAnswer{Status: 200, Checks: histChecks("FED-1", "other_commit")})
	}
	for _, c := range []struct {
		name  string
		fault func(h *resultsHistoryInput)
		want  measureState
	}{
		{"an own result off the branch after the store", func(h *resultsHistoryInput) {
			h.Window.Reads = append(h.Window.Reads, offBranch(20, historyRouteV2, histAt.Add(time.Second)))
		}, measureFail},
		{"an own result off the branch before the store", func(h *resultsHistoryInput) {
			h.Window.Reads = append(h.Window.Reads, offBranch(20, historyRouteV2, histAt.Add(-1500*time.Millisecond)))
		}, measurePass},
		{"an own result off the branch after the next move", func(h *resultsHistoryInput) {
			h.Window.Reads = append(h.Window.Reads, offBranch(20, historyRouteV2, h.Moves[0].Until))
		}, measurePass},
		{"an own result not no before the move", func(h *resultsHistoryInput) {
			h.Answers[historyCaptureBefore] = histCapture(historyCaptureBefore, "at_basis")
		}, measureUnmeasured},
		{"an own result no v2 read saw", func(h *resultsHistoryInput) {
			h.Window.Reads = slices.DeleteFunc(h.Window.Reads, func(r historyRead) bool {
				return r.Class == historyReadMoved && r.Issue == "FED-1" && r.Route == historyRouteV2
			})
		}, measureUnmeasured},
		{"a stored move whose tip branch_tips never named", func(h *resultsHistoryInput) { h.Moves[3].StoredAt = time.Time{} }, measureUnmeasured},
		{"a move with no own result", func(h *resultsHistoryInput) { h.Moves[0].Own = nil }, measureUnmeasured},
		{"the planned late redelivery, which has no own result", func(h *resultsHistoryInput) { h.Moves[2].Own = nil }, measurePass},
		{"no move the fake took", func(h *resultsHistoryInput) {
			h.MovesUnread = resultsHistoryWindowFile + " holds no move the fake took"
		}, measureUnmeasured},
	} {
		h := goodHistory()
		c.fault(h)
		wantHistoryState(t, historyMeasuresOf(h), "results.moves.no_reused", c.want, c.name)
	}
}

// The late-push control: the intake's comparison of the late push's two tips in the fake's log
// after its delivery, branch_tips naming the overtaking push after it, and the result at the late
// push's commit standing as main's; each observation missing or wrong fails or leaves it
// unmeasured.
func TestTheLatePushControlNeedsEachObservation(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		fault func(h *resultsHistoryInput)
		want  measureState
	}{
		{"no intake comparison in the log", func(h *resultsHistoryInput) { h.Window.Requests = h.Window.Requests[:1] }, measureFail},
		{"the comparison before the delivery", func(h *resultsHistoryInput) {
			h.Window.Requests[1].At = h.Window.LatePush.DeliveredAt.Add(-time.Minute)
		}, measureFail},
		{"branch_tips moved back to the late push", func(h *resultsHistoryInput) { h.Window.LatePush.Tips[1].Tip = histLate0 }, measureFail},
		{"the result unlike main's", func(h *resultsHistoryInput) {
			h.Answers[historyCaptureMain].Issues[5].Routes[historyRouteV1] = historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-late", histLate0, "other_commit", "")}}
		}, measureFail},
		{"no request log", func(h *resultsHistoryInput) { h.Window.Requests = nil }, measureUnmeasured},
		{"the request log read failed", func(h *resultsHistoryInput) {
			h.Window.Requests, h.Window.RequestsUnread = nil, "the fake's request log of the window: Get \"/_githubfake/requests?after=12\": answered 500"
		}, measureUnmeasured},
		{"every branch_tips reading failed", func(h *resultsHistoryInput) {
			for i := range h.Window.LatePush.Tips {
				h.Window.LatePush.Tips[i] = historyTipReading{At: histAt, Error: "timeout"}
			}
		}, measureUnmeasured},
		{"no late push recorded", func(h *resultsHistoryInput) { h.Window.LatePush = nil }, measureUnmeasured},
		{"never delivered", func(h *resultsHistoryInput) { h.Window.LatePush.DeliveredAt = time.Time{} }, measureUnmeasured},
		{"no planned result", func(h *resultsHistoryInput) { h.Late = nil }, measureUnmeasured},
		{"main's read failed", func(h *resultsHistoryInput) {
			h.Answers[historyCaptureMain].Issues[5].Routes[historyRouteV2] = historyRouteAnswer{Status: 503, Checks: []historyCheck{}}
		}, measureUnmeasured},
	} {
		h := goodHistory()
		c.fault(h)
		wantHistoryState(t, historyMeasuresOf(h), "results.moves.late_push", c.want, c.name)
	}
}

// Side bases: the result at a commit only the side push brings answers, after Dispatch stored the
// side tip and in the head capture, as main does; its designated read turning at_basis while
// main's stays fails; no such read, no stored side tip, or no side move leaves it unmeasured.
func TestTheSideBaseLineComparesTheSideResultWithMain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		fault func(h *resultsHistoryInput)
		want  measureState
	}{
		{"the designated read at_basis", func(h *resultsHistoryInput) {
			h.Window.Reads[8].Answer = &historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-side", histSide, "at_basis", "")}}
		}, measureFail},
		{"the head capture at_basis", func(h *resultsHistoryInput) {
			h.Answers[historyCaptureHead].Issues[6].Routes[historyRouteV2] = historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-side", histSide, "at_basis", "")}}
		}, measureFail},
		{"no designated read", func(h *resultsHistoryInput) {
			h.Window.Reads = slices.DeleteFunc(h.Window.Reads, func(r historyRead) bool { return r.Class == historyReadSide })
		}, measureUnmeasured},
		{"a designated read before the store", func(h *resultsHistoryInput) {
			h.Window.Reads = slices.DeleteFunc(h.Window.Reads, func(r historyRead) bool { return r.Class == historyReadSide && r.Route == historyRouteV2 })
			h.Window.Reads[8].At, h.Window.Reads[8].Answer = h.Moves[1].StoredAt.Add(-time.Second),
				&historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-side", histSide, "at_basis", "")}}
		}, measureUnmeasured},
		{"no stored side tip", func(h *resultsHistoryInput) { h.Moves[1].StoredAt = time.Time{} }, measureUnmeasured},
		{"no side move", func(h *resultsHistoryInput) { h.Moves = slices.Delete(h.Moves, 1, 2) }, measureUnmeasured},
	} {
		h := goodHistory()
		c.fault(h)
		wantHistoryState(t, historyMeasuresOf(h), "results.moves.side_base", c.want, c.name)
	}
}

// The census: each window GET claiming k comparisons needs k fixed comparisons of a pair of its
// issue in the fake's log within the tolerance of its span; more is reported, fewer fails; a row
// eligible for two GETs makes both ambiguous; a skew above the tolerance leaves it unmeasured.
func TestTheComparisonCensusMatchesEachClaimInTheFakesLog(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		fault func(h *resultsHistoryInput)
		want  measureState
	}{
		{"a claim with no comparison in its span", func(h *resultsHistoryInput) { h.Window.Requests[0].At = histAt.Add(-5 * time.Second) }, measureFail},
		{"a comparison 500 ms past the span, inside the tolerance", func(h *resultsHistoryInput) {
			h.Window.Requests[0].At = h.Access.Get.Claims[0].End.Add(500 * time.Millisecond)
		}, measurePass},
		{"a claim of one with two comparisons of its pair", func(h *resultsHistoryInput) {
			again := h.Window.Requests[0]
			again.Seq = 3
			h.Window.Requests = append(h.Window.Requests, again)
		}, measurePass},
		{"a comparison of another issue's commits", func(h *resultsHistoryInput) { h.Window.Requests[0].Commits = []string{histF1, histMerge} }, measureFail},
		{"two overlapping GETs of one issue sharing one comparison", func(h *resultsHistoryInput) {
			h.Access.Get.Claims = append(h.Access.Get.Claims, historyGetClaim{Issue: "REF-1", Route: historyRouteV2, Start: histAt, End: histAt.Add(300 * time.Millisecond), Claimed: 1})
		}, measureUnmeasured},
		{"a skew above the tolerance", func(h *resultsHistoryInput) { h.Window.Skew[0].Date = histAt.Add(3 * time.Second) }, measureUnmeasured},
		{"no clock reading", func(h *resultsHistoryInput) { h.Window.Skew = nil }, measureUnmeasured},
		{"no request log", func(h *resultsHistoryInput) { h.Window.Requests = nil }, measureUnmeasured},
		{"the request log read failed", func(h *resultsHistoryInput) {
			h.Window.Requests, h.Window.RequestsUnread = nil, "the fake's request log of the window: Get \"/_githubfake/requests?after=12\": answered 500"
		}, measureUnmeasured},
		{"no GET in the window", func(h *resultsHistoryInput) { h.Access.Get.InWindow, h.Access.Get.Claims = 0, nil }, measureUnmeasured},
		{"no claim", func(h *resultsHistoryInput) { h.Access.Get.Claims = nil }, measurePass},
	} {
		h := goodHistory()
		c.fault(h)
		m := wantHistoryState(t, historyMeasuresOf(h), "results.get.comparison_census", c.want, c.name)
		if c.name == "a claim of one with two comparisons of its pair" && !strings.Contains(m.Reason, "1 with more comparisons than claimed") {
			t.Errorf("results.get.comparison_census names %q, want the claim with more comparisons reported", m.Reason)
		}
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
	plan.Heads = []historyHead{{Repo: "acme/widgets", Number: 7, SHA: histWhole, IssueKey: "FED-1", Class: historyClassFed, Whole: true},
		{Repo: "acme/widgets", Number: 9, SHA: histLeft, IssueKey: "LEFT-1", Class: historyClassLeftOut}, {Repo: "acme/widgets", SHA: sha["X"], Class: historyClassFed}}
	plan.Written = &historyWritten{Key: "LEFT-1", Repo: "acme/widgets", Number: 9, SHA: histLeft, MergeCommit: historySHA(40), Filler: historySHA(41)}
	plan.Watches = []githubfake.Rule{{ID: "watch-left", Class: historyCommitPullsClass}, {ID: "watch-compare", Class: historyCompareClass}}
	plan.CISubjects = []historyCISubject{{Issue: "FED-1", Check: "ci", Repo: "acme/widgets", SHA: histWhole}}
	plan.Prewindow.Results = []historyResult{{Issue: "FED-1", Commit: histF1, Kind: historyResultOffBranch, Carried: histTip},
		{Issue: "STALE-1", Commit: histStale, Kind: historyResultStaleNo}, {Issue: "LATE-1", Commit: histLate0, Kind: historyResultLatePush}}
	plan.Window = []historyStep{{Kind: historyStepPush, Move: &githubfake.Move{Repository: "acme/widgets", Branch: "main", Tip: histTip}, Issues: []string{"FED-1"},
		Own: &historyResult{Issue: "FED-1", Commit: histF1, Merge: histMerge, Kind: historyResultMoveOwn}},
		{Kind: historyStepStaleOpen, After: histTip, Issues: []string{"STALE-1"}},
		{Kind: historyStepForced, Rule: &githubfake.Rule{ID: "refuse-forced", Status: 502, Times: 1}},
		{Kind: historyStepResult, Result: &historyResult{Issue: "REF-1", Kind: historyResultRefusedWrite, Refuse: &githubfake.Rule{ID: "refuse-write", Status: 502, Times: 1}}},
		{Kind: historyStepResult, Rule: &githubfake.Rule{ID: "refuse-never", Status: 502}},
		{Kind: historyStepLatePush, Move: &githubfake.Move{Repository: "acme/widgets", Branch: "main", Tip: histLate0}, Issues: []string{"LATE-1"}},
		{Kind: historyStepLatePush, Move: &githubfake.Move{Repository: "acme/widgets", Branch: "main", Tip: histLate1}}}
	writeJudgeStepJSON(t, dir, resultsHistoryPlanFile, plan)
	h := goodHistory()
	writeJudgeStepJSON(t, dir, resultsHistoryFeedFile, h.Feed)
	h.Window.Reads[0].Answer = &historyRouteAnswer{Status: 200, Checks: histChecks("FED-1", "at_basis")}
	h.Window.Steps = append(h.Window.Steps, historyStepRun{Kind: historyStepLatePush, Repo: "acme/widgets", Branch: "main", Tip: histLate1, StoredAt: histAt.Add(29 * time.Second)})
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
// carries, the results GETs of the build under test by route and those that sent other than
// comparisons, the window's GETs that claim comparisons with their spans, each GET an unread
// fact's failed_by names, and the result writes' github_calls in the window, each request once
// though two logs hold its line; main's log and main's capture reads are not the build under
// test. A rule that refuses no time is no refusal rule, and a comparison watch is not judged. The
// moves come from the plan's steps, the fake's moves and Dispatch's stores: the late push the
// later one overtook, each move until the next reached the fake. Only stale, left-out, moved and
// side reads keep answers.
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
	if len(h.CISubjects) != 1 || h.CISubjects[0].SHA != histWhole || !slices.Equal(h.Watches, []string{"watch-left"}) || !slices.Equal(h.Unwatched, []string{"watch-compare"}) ||
		!slices.Equal(h.Refusals, []string{"refuse-forced", "refuse-write"}) || len(h.Stale) != 1 || h.Stale[0].Commit != histStale || len(h.Carried) != 1 ||
		h.Carried[0].Commit != histF1 || h.Late == nil || h.Late.Commit != histLate0 || !slices.Equal(h.Written, []string{"LEFT-1"}) ||
		!slices.Contains(h.Withheld["LEFT-1"], histLeft) || !slices.Contains(h.Withheld["LEFT-1"], historySHA(40)) ||
		len(h.Answers) != 3 || h.Fill == nil || h.Facts == nil || h.Facts.Label != historyCaptureHead {
		t.Errorf("judge-input kept %+v, want the plan's CI subject, judged and comparison watches, refusal rules, carried, stale and late results, the written issue's head and merge, three captures, the fill and the head's unread facts", h)
	}
	if n := h.Names["FED-1"]; n.Repo != "acme/widgets" || !slices.Contains(n.Commits, histWhole) || !slices.Contains(n.Commits, histF1) || !slices.Contains(n.Pulls, 7) {
		t.Errorf("FED-1's names are %+v, want its repository, head, result commit and pull request", n)
	}
	if h.StaleTip.Tip != histTip || !h.StaleTip.StoredAt.Equal(histAt.Add(-time.Second)) || !h.StaleTip.Until.Equal(histAt.Add(27*time.Second)) {
		t.Errorf("judge-input kept the stale tip %+v, want the push's tip stored a second before the reads, judged until the next move reached the fake", h.StaleTip)
	}
	byTip := map[string]historyMoveFact{}
	for _, m := range h.Moves {
		byTip[m.Tip] = m
	}
	if m := byTip[histTip]; !m.Default || m.Own == nil || m.Own.Commit != histF1 || !m.TakenAt.Equal(histAt.Add(-2*time.Second)) || m.LateRedelivery {
		t.Errorf("the push's move is %+v, want the default branch's, its own result, taken at the fake's time and judged, not left out", m)
	}
	if m := byTip[histLate0]; !m.LateRedelivery || m.Own != nil || !m.StoredAt.IsZero() {
		t.Errorf("the late push's move is %+v, want the planned late redelivery: the plan gives it no result of its own, and branch_tips never named it", m)
	}
	if got := h.Access.Get; got.Lines != 4 || got.Routes[historyRouteV1] != 3 || got.Routes[historyRouteV2] != 1 || got.Differing != 1 || got.NonComparison != 1 || !strings.Contains(got.First, "dispatch/1.0") {
		t.Errorf("the results GET lines sum to %+v, want 4 lines of the build under test (3 of v1), 1 that sent a request no comparison", got)
	}
	if claims := h.Access.Get.Claims; len(claims) != 1 || claims[0].Issue != "FED-1" || claims[0].Route != historyRouteV2 || claims[0].Claimed != 2 ||
		claims[0].End.Sub(claims[0].Start) != 12*time.Millisecond {
		t.Errorf("the window's claims are %+v, want FED-1's v2 GET claiming 2 over its 12 ms", claims)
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
		if keeps := slices.Contains(historyAnsweredReadClasses, r.Class); keeps != (r.Answer != nil) {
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
