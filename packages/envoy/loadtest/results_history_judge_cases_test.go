package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// A step that holds the fill record and no plan, as a run with the fill and no results history
// writes, is judged on its fill and the window's GitHub sends alone: no other line, and
// results.github_requests_per_read stays gated.
func TestAStepHoldingOnlyTheFillRecordIsJudgedOnTheFillAlone(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, resultsHistoryFillFile, historyFill{Command: "envoy-dispatch results-fill", Placement: "before-window",
		Started: winStart.Add(-10 * time.Minute), Ended: winStart.Add(-5 * time.Minute), Exit: new(0), LastLine: "results-fill: filled 3 issues"})
	j := readAssembledInput(t, dir)
	if j.ResultsHistory == nil || j.ResultsHistory.Unread != "" {
		t.Fatalf("judge-input kept %+v, want the fill record read alone", j.ResultsHistory)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	in.Window = windowSeries{Delta: goodHistoryDelta()}
	in.GitHubFake = &githubFakeWindow{URL: "http://github-fake:9022"}
	ms := runJudgeMeasures(in)
	if m := wantHistoryState(t, ms, "results.fill", measurePass, "a fill that ended 0"); !strings.Contains(m.Reason, "filled 3 issues") {
		t.Errorf("results.fill names %q, want the fill's last line", m.Reason)
	}
	if m := measureByID(t, ms, "results.sends.intake"); m.Value == nil || *m.Value != 7 {
		t.Errorf("results.sends.intake is %+v, want the window's 7 intake requests", m)
	}
	if m := measureByID(t, ms, "results.github_requests_per_read"); !m.Gated {
		t.Errorf("results.github_requests_per_read is %+v, want it gated as in a run without the history", m)
	}
	for _, m := range ms {
		if strings.HasPrefix(m.ID, "results.history.") || strings.HasPrefix(m.ID, "results.complete_reads.") || m.ID == "results.withheld" {
			t.Errorf("a step with the fill alone holds %s", m.ID)
		}
	}
}

// results.fill fails a fill that exited non-zero, one that never started, and an at-minute fill
// that ended after the window.
func TestTheFillLineFailsAFailedOrLateFill(t *testing.T) {
	t.Parallel()
	window := reportWindow{From: histAt.Add(-10 * time.Minute), To: histAt.Add(50 * time.Minute)}
	for _, c := range []struct {
		name string
		fill historyFill
	}{
		{"a fill that exited 1", historyFill{Placement: "before-window", Started: histAt.Add(-time.Hour), Ended: histAt.Add(-50 * time.Minute), Exit: new(1), LastLine: "results-fill: read failed"}},
		{"a fill that never started", historyFill{Placement: "before-window", Why: "no Dispatch pod answered"}},
		{"an at-minute fill that ended after the window", historyFill{Placement: "at-minute:5", Started: histAt.Add(-5 * time.Minute), Ended: window.To.Add(time.Minute), Exit: new(0)}},
	} {
		h := goodHistory()
		h.Fill = &c.fill
		ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: goodHistoryDelta()}, ResultsHistory: h, Measured: window})
		wantHistoryState(t, ms, "results.fill", measureFail, c.name)
	}
}

// A whole head's CI unread on v2, where v1 reads it, fails the line.
func TestACIUnreadOnV2AloneFails(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Answers[historyCaptureHead].Issues[0].Routes[historyRouteV2] = historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-fed", histF1, "at_basis", ""), histCI("unread")}}
	wantHistoryState(t, historyMeasuresOf(h), "results.answers.ci_unread_whole_heads", measureFail, "a whole head unread on v2 alone")
}

// complete_reads.github_calls is unmeasured unless every complete read has an access line with
// github_calls: a v2 read with no line, or a line with no github_calls, leaves it unmeasured.
func TestCompleteReadsWithoutEveryAccessLineAreUnmeasured(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	delete(h.Access.Reads, "loadgen-results-history/complete/2")
	wantHistoryState(t, historyMeasuresOf(h), "results.complete_reads.github_calls", measureUnmeasured, "no access line of the v2 complete read")
	h = goodHistory()
	h.Access.Reads["loadgen-results-history/complete/2"] = historyAccessLine{Status: 200}
	wantHistoryState(t, historyMeasuresOf(h), "results.complete_reads.github_calls", measureUnmeasured, "a v2 access line with no github_calls")
}

// A pass answered no before the moves is no stored no a move could reuse: only a result on a
// commit a later move carries, standing other_commit, counts.
func TestNosBeforeTheMovesCountOnlyResultsAMoveCarries(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Answers[historyCaptureBefore] = histCapture(historyCaptureBefore, "at_basis")
	h.Answers[historyCaptureBefore].Issues[1].Routes[historyRouteV1] = historyRouteAnswer{Status: 200, Checks: []historyCheck{{BlockID: "after", ComparedWith: []historyBasis{}, PassAnswer: "no", PassReason: "no_result"}}}
	if m := measureByID(t, historyMeasuresOf(h), "results.history.nos_before_moves"); m.Value == nil || *m.Value != 0 {
		t.Errorf("results.history.nos_before_moves is %+v, want 0: the before capture holds no carried result standing other_commit", m)
	}
}

// The fake's count of a capture read's sends is judged also where Dispatch's access line reports
// no GitHub call.
func TestACaptureReadsFakeSendsCountWhereDispatchReportsNone(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Answers[historyCaptureHead].Reads[0].Fake = map[string]int{githubfake.DependencyCI: 2}
	m := wantHistoryState(t, historyMeasuresOf(h), "results.get.sends.ci", measureFail, "2 check-run reads the access line does not count")
	if m.Value == nil || *m.Value != 2 {
		t.Errorf("results.get.sends.ci is %v, want 2", m.Value)
	}
}

// results.sends.result_writes sums the github_calls of the window's result writes' access lines
// (POST to either results route), not every request of the api caller.
func TestResultWritesSendsComeFromTheWriteAccessLines(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	historyStepFiles(t, dir)
	post := func(line string) string { return strings.Replace(line, "method=GET", "method=POST", 1) }
	lines := []string{
		post(historyAccessLogLine("/api/v1/issues/{key}/results", "/api/v1/issues/FED-1/results", "dispatch/1.0", "github_calls=2 log_id=w1")),
		post(historyAccessLogLine("/api/v2/issues/{key}/results", "/api/v2/issues/REF-1/results", "dispatch/1.0", "github_calls=1 log_id=w2")),
		strings.Replace(post(historyAccessLogLine("/api/v1/issues/{key}/results", "/api/v1/issues/FED-1/results", "dispatch/1.0", "github_calls=5 log_id=w3")),
			"time=2026-12-01T12:10:00.000Z", "time=2026-12-01T13:00:00.000Z", 1),
	}
	if err := os.WriteFile(filepath.Join(dir, "results-history-dispatch-head.log"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	readAssembledInput(t, dir)
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m := measureByID(t, runJudgeMeasures(in), "results.sends.result_writes"); m.Value == nil || *m.Value != 3 {
		t.Errorf("results.sends.result_writes is %+v, want the 3 calls of the two writes in the window", m)
	}
}

// A stale read after the answer turned known still sends no GitHub request.
func TestStaleReadsAfterTheAnswerTurnedKnownStillSendNothing(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	later := h.Window.Reads[4]
	later.ID, later.At, later.Route = 7, later.At.Add(5*time.Second), historyRouteV2
	h.Window.Reads = append(h.Window.Reads, later)
	h.Access.Reads["loadgen-results-history/stale/7"] = historyAccessLine{Status: 200, GitHubCalls: new(int64(1))}
	wantHistoryState(t, historyMeasuresOf(h), "results.stale_no", measureFail, "a v2 stale read after the answer was known sent a request")
}

// The stale no's known answer is judged on the fake's tips at the read's time, not on main's
// capture after the window.
func TestTheStaleNoIsJudgedOnTheFakesTipsNotMainsCapture(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	for _, route := range []string{historyRouteV1, historyRouteV2} {
		h.Answers[historyCaptureMain].Issues[3].Routes[route] = historyRouteAnswer{Status: 200, Checks: []historyCheck{histAfter("r-stale", histStale, "unknown", "read_failed")}}
	}
	wantHistoryState(t, historyMeasuresOf(h), "results.stale_no", measurePass, "main's capture answers the stale result otherwise after the window")
}

// The refused write's result must stand on both routes in both captures.
func TestTheRefusedWriteNeedsBothRoutesInBothCaptures(t *testing.T) {
	t.Parallel()
	for _, label := range []string{historyCaptureHead, historyCaptureMain} {
		h := goodHistory()
		delete(h.Answers[label].Issues[4].Routes, historyRouteV2)
		wantHistoryState(t, historyMeasuresOf(h), "results.refused_write", measureFail, "the "+label+" capture lacks the refused issue's v2 answer")
	}
}

// The refused write needs the fake's one refusal of its planned pair.
func TestTheRefusedWriteNeedsTheFakesOneRefusalOfItsPair(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Window.Rules["refuse-write"] = githubfake.RuleCounts{Matched: 1}
	wantHistoryState(t, historyMeasuresOf(h), "results.refused_write", measureFail, "the fake refused no pair read")
}

// A move branch_tips never named leaves results.moves.no_reused unmeasured; no time after the push
// stands in for it.
func TestAMoveDispatchNeverStoredLeavesTheMovesLineUnmeasured(t *testing.T) {
	t.Parallel()
	plan, sha := historyMovesFixture()
	window := &historyWindowRecord{
		Moves: []githubfake.MoveRecord{{Repository: "acme/widgets", Branch: "main", Tip: sha["F1"], At: histAt}},
		Steps: []historyStepRun{{Kind: historyStepPush, Repo: "acme/widgets", Branch: "main", Tip: sha["F1"], PushedAt: histAt}},
		Reads: []historyRead{historyMovedRead(1, historyReadMoved, histAt.Add(31*time.Second), sha["F1"], "at_basis", sha["M"])},
	}
	h := goodHistory()
	h.Moves = historyMovesOf(plan, window)
	wantHistoryState(t, historyMeasuresOf(h), "results.moves.no_reused", measureUnmeasured, "a move branch_tips never named")
}

// Each stored move needs a window read made while it was the fake's tip; a read of the first
// move alone leaves the line unmeasured.
func TestEachStoredMoveNeedsAReadWhileItWasTheTip(t *testing.T) {
	t.Parallel()
	plan, sha := historyMovesFixture()
	window := &historyWindowRecord{
		Moves: []githubfake.MoveRecord{{Repository: "acme/widgets", Branch: "main", Tip: sha["F1"], At: histAt},
			{Repository: "acme/widgets", Branch: "main", Tip: sha["T0"], At: histAt.Add(time.Minute)}},
		Steps: []historyStepRun{{Kind: historyStepPush, Repo: "acme/widgets", Branch: "main", Tip: sha["F1"], StoredAt: histAt.Add(2 * time.Second)},
			{Kind: historyStepForced, Repo: "acme/widgets", Branch: "main", Tip: sha["T0"], StoredAt: histAt.Add(62 * time.Second)}},
		Reads: []historyRead{historyMovedRead(1, historyReadMoved, histAt.Add(3*time.Second), sha["F1"], "at_basis", sha["M"])},
	}
	h := goodHistory()
	h.Moves = historyMovesOf(plan, window)
	wantHistoryState(t, historyMeasuresOf(h), "results.moves.no_reused", measureUnmeasured, "the second move seen by no read")
}

// A left-out watch that matched at any time since it was armed fails the line, though no
// left-out read was in flight then.
func TestAWithheldWatchMatchedOutsideEveryReadFails(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Window.Rules["watch-left"] = githubfake.RuleCounts{Matched: 1}
	wantHistoryState(t, historyMeasuresOf(h), "results.withheld", measureFail, "a watch matched outside every left-out read")
}

// A home of unread facts the head capture could not read leaves the line unmeasured.
func TestTheWithheldLineNeedsEveryUnreadHomeRead(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	delete(h.Facts.FailedBy, "pull_request_merge_unread")
	h.Facts.Absent = []string{"pull_request_merge_unread"}
	wantHistoryState(t, historyMeasuresOf(h), "results.withheld", measureUnmeasured, "the merge-state home unread")
}

// The unread facts judged are the head capture's: main's leaves the line unmeasured.
func TestTheWithheldLineReadsTheHeadCapturesUnreadRecord(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	h.Facts.Label = historyCaptureMain
	wantHistoryState(t, historyMeasuresOf(h), "results.withheld", measureUnmeasured, "main's unread facts")
}

// judge-input reads the head capture's own unread record and finds a results GET its failed_by
// names.
func TestJudgeInputFindsAGetInTheHeadCapturesUnreadRecord(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	historyStepFiles(t, dir)
	_ = os.Remove(filepath.Join(dir, "results-history-unread.json"))
	writeJudgeStepJSON(t, dir, "results-history-unread-head.json", historyUnreadRecord{Label: "head", FailedBy: map[string][]string{"commit_pull_coverage": {"g7"}}})
	line := historyAccessLogLine(resultsV1, "/api/v1/issues/LEFT-1/results", "dispatch/1.0", "github_calls=0 log_id=g7")
	if err := os.WriteFile(filepath.Join(dir, "results-history-dispatch-head.log"), []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := readAssembledInput(t, dir).ResultsHistory
	if h == nil || len(h.Access.UnreadNamed) != 1 || !strings.Contains(h.Access.UnreadNamed[0], "g7") {
		t.Fatalf("judge-input kept %+v, want the GET g7 the head's unread record names", h)
	}
	wantHistoryState(t, historyMeasuresOf(h), "results.withheld", measureFail, "a GET an unread row names")
}

// The withheld read's cause line must name a commit of the read's left-out heads.
func TestTheWithheldCauseLineMustNameAWithheldCommit(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	historyStepFiles(t, dir)
	lines := []string{
		`time=2026-12-01T12:10:00.000Z level=INFO msg="dispatch: a results read could not learn a fact its answer rests on" log_id=g4 repository=acme/widgets commit=` + historySHA(99),
		historyAccessLogLine(resultsV1, "/api/v1/issues/LEFT-1/results", "loadgen-results-history/withheld/6", "github_calls=0 log_id=g4"),
	}
	if err := os.WriteFile(filepath.Join(dir, "results-history-dispatch-head.log"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := readAssembledInput(t, dir).ResultsHistory
	if h == nil {
		t.Fatal("judge-input kept no results history")
	}
	wantHistoryState(t, historyMeasuresOf(h), "results.withheld", measureFail, "a cause line naming no commit of the left-out heads")
}

// The capture reads the merge-state home of unread facts, pull_request_merge_unread.
func TestTheCaptureReadsTheMergeStateUnreadHome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	base := isolatedTestDatabaseURL(t, ctx, database)
	for _, sql := range []string{
		`create schema merge_unread_fixture`,
		`create table merge_unread_fixture.pull_request_merge_unread (repo text, number int, failed_by text not null)`,
		`insert into merge_unread_fixture.pull_request_merge_unread values ('acme/widgets', 7, 'log-m')`,
	} {
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	rec, err := readHistoryUnread(ctx, base+sep+"search_path=merge_unread_fixture", "head")
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.FailedBy["pull_request_merge_unread"]; !slices.Equal(got, []string{"log-m"}) {
		t.Errorf("the record reads %v of pull_request_merge_unread, want its log-m", rec.FailedBy)
	}
}

// The capture keeps every dependency the fake counts, also one it has not seen before.
func TestTheCaptureReadsEveryDependencyTheFakeCounts(t *testing.T) {
	t.Parallel()
	var sent atomic.Int64
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == githubfake.CountsPath {
			_, _ = fmt.Fprintf(w, `{"requests":{},"dependencies":{"ci":0,"comparison_other_page":%d}}`, sent.Load())
			return
		}
		sent.Add(1)
	}))
	t.Cleanup(fake.Close)
	d := newCaptureDispatch(t, fake.URL, func(string, string) (int, string) { return http.StatusOK, `{"checks":[],"items":[]}` })
	dir := t.TempDir()
	plan := writeCapturePlan(t, dir)
	out := filepath.Join(dir, "answers.json")
	if err := runResultsHistoryCapture([]string{"-plan", plan, "-url", d.server.URL, "-token-file", filepath.Join(dir, "token"),
		"-label", "head", "-fake", fake.URL, "-out", out}); err != nil {
		t.Fatalf("results-history-capture: %v", err)
	}
	for _, r := range readCapture(t, out).Reads {
		want := 0
		if r.Issue == "HIST-2" {
			want = 1
		}
		if got, held := r.Fake["comparison_other_page"]; !held || got != want {
			t.Errorf("read %d of %s records %v, want comparison_other_page %d", r.ID, r.Issue, r.Fake, want)
		}
	}
}

// A complete read of a filled issue before the fill ended is not judged; after it, it is.
func TestCompleteReadsOfFilledIssuesCountOnlyAfterTheFill(t *testing.T) {
	t.Parallel()
	read := historyRead{ID: 8, Class: historyReadComplete, Route: historyRouteV1, Issue: "FILL-1", Status: 200, NotKnown: 1,
		Reasons: []string{"check after: pass_stands unknown (not_recorded)"}}
	for _, c := range []struct {
		name string
		at   time.Time
		want measureState
	}{
		{"a read before the fill ended", histAt.Add(-6 * time.Minute), measurePass},
		{"a read after the fill ended", histAt.Add(time.Minute), measureFail},
	} {
		h := goodHistory()
		h.Fill = &historyFill{Placement: "before-window", Started: histAt.Add(-20 * time.Minute), Ended: histAt.Add(-5 * time.Minute), Exit: new(0)}
		r := read
		r.At = c.at
		h.Window.Reads = append(h.Window.Reads, r)
		wantHistoryState(t, historyMeasuresOf(h), "results.complete_reads.not_known", c.want, c.name)
	}
}
