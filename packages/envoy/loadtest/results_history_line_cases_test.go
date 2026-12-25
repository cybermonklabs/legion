package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

func lineCaseMap(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func lineCaseStep(t *testing.T, files map[string]any, log ...string) *resultsHistoryInput {
	t.Helper()
	dir := judgeInputFixture(t)
	for name, v := range files {
		writeJudgeStepJSON(t, dir, name, v)
	}
	if err := os.WriteFile(filepath.Join(dir, "results-history-dispatch-head.log"), []byte(strings.Join(log, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := readAssembledInput(t, dir).ResultsHistory
	if h == nil || h.Unread != "" {
		t.Fatalf("judge-input kept the results history as %+v, want it read", h)
	}
	return h
}

func lineCaseAfter(merge, id, commit, answer, reason string) historyCheck {
	return historyCheck{BlockID: "after", ComparedWith: []historyBasis{{Kind: "branch", Branch: "main", MergeCommit: merge}}, PassAnswer: "yes",
		Results: []historyStanding{{ID: id, Commit: commit, Answer: answer, Reason: reason}}}
}

func lineCaseAnswers(label string, issues map[string]historyRouteAnswer) historyAnswers {
	a := historyAnswers{Schema: 1, Label: label, At: histAt}
	for _, key := range sortedKeys(issues) {
		a.Issues = append(a.Issues, historyIssueAnswers{Key: key, Class: historyClassFed,
			Routes: map[string]historyRouteAnswer{historyRouteV1: issues[key], historyRouteV2: issues[key]}})
	}
	return a
}

func lineCaseAccess(class string, id int64, extra string) string {
	route, path := resultsV1, "/api/v1/issues/X-1/results"
	if id%2 == 0 {
		route, path = resultsV2, "/api/v2/issues/X-1/checks"
	}
	return historyAccessLogLine(route, path, fmt.Sprintf("loadgen-results-history/%s/%d", class, id), extra)
}

// Parity is judged over the plan's fed and filled issues on both routes: a planned issue the head
// capture lacks, or one route of it, is missing evidence, and the line is unmeasured.
func TestParityIsJudgedOnThePlannedPopulation(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	head := h.Answers[historyCaptureHead]
	head.Issues = slices.DeleteFunc(slices.Clone(head.Issues), func(i historyIssueAnswers) bool { return i.Key == "FILL-1" })
	h.Answers[historyCaptureHead] = head
	if m := wantHistoryState(t, historyMeasuresOf(h), "results.answers.differ_from_main", measureUnmeasured, "a planned filled issue the head capture lacks"); !strings.Contains(m.Reason, "FILL-1") {
		t.Errorf("results.answers.differ_from_main names %q, want FILL-1", m.Reason)
	}

	h = goodHistory()
	delete(h.Answers[historyCaptureHead].Issues[0].Routes, historyRouteV2)
	if m := wantHistoryState(t, historyMeasuresOf(h), "results.answers.differ_from_main", measureUnmeasured, "a fed issue's v2 answer the head capture lacks"); !strings.Contains(m.Reason, "FED-1") {
		t.Errorf("results.answers.differ_from_main names %q, want FED-1", m.Reason)
	}
}

// Two failed answers are never compared, and a failed main read is missing evidence, not a
// difference: two matching 503s, and main's read with no answer against the head's 200, leave the
// line unmeasured.
func TestFailedAnswersAreMissingEvidenceNotParity(t *testing.T) {
	t.Parallel()
	h := goodHistory()
	for _, label := range []string{historyCaptureHead, historyCaptureMain} {
		h.Answers[label].Issues[0].Routes[historyRouteV1] = historyRouteAnswer{Status: 503, Checks: []historyCheck{}}
	}
	wantHistoryState(t, historyMeasuresOf(h), "results.answers.differ_from_main", measureUnmeasured, "two matching 503s")

	h = goodHistory()
	h.Answers[historyCaptureMain].Issues[0].Routes[historyRouteV1] = historyRouteAnswer{Status: 0, Checks: []historyCheck{}}
	wantHistoryState(t, historyMeasuresOf(h), "results.answers.differ_from_main", measureUnmeasured, "main's read with no answer against the head's 200")
}

// The stale no's first answer once Dispatch stored it, as the stored state read just before and
// just after the GET shows, must equal main's answer of the same result: an answer that the
// fake's tip would allow but main does not give fails.
func TestTheStaleNoTakesMainsAnswerOnceTheAnswerIsStored(t *testing.T) {
	t.Parallel()
	plan, sha := historyMovesFixture()
	t0 := histAt
	plan.Schema = 1
	plan.Issues = []historyIssue{{Key: "STALE-1", Class: historyClassFed, Repo: "acme/widgets", Stale: true, Capture: true}}
	plan.Prewindow.Results = []historyResult{{Issue: "STALE-1", Check: "after", Commit: sha["X"], Kind: historyResultStaleNo}}
	plan.Window = []historyStep{{At: 0.4, Kind: historyStepPush, Move: &githubfake.Move{Repository: "acme/widgets", Branch: "main", Tip: sha["F1"]}},
		{At: 0.4, Kind: historyStepStaleOpen, Issues: []string{"STALE-1"}, After: sha["F1"]}}
	window := historyWindowRecord{Schema: 1,
		Moves: []githubfake.MoveRecord{{Repository: "acme/widgets", Branch: "main", Tip: sha["F1"], At: t0}},
		Steps: []historyStepRun{{Kind: historyStepPush, Repo: "acme/widgets", Branch: "main", Tip: sha["F1"], PushedAt: t0, StoredAt: t0.Add(time.Second)}}}
	unstored := map[string]any{"tip": sha["F1"], "row": false}
	stored := map[string]any{"tip": sha["F1"], "row": true, "on_branch": false, "compared_tip": sha["F1"]}
	var reads []any
	var log []string
	for i, c := range []struct {
		answer, reason string
		state          map[string]any
	}{{"unknown", "not_recorded", unstored}, {"unknown", "not_recorded", unstored}, {"other_commit", "", stored}, {"other_commit", "", stored}} {
		id := int64(i + 1)
		route := historyRouteV1
		if id%2 == 0 {
			route = historyRouteV2
		}
		notKnown := 0
		if c.answer == "unknown" {
			notKnown = 1
		}
		read := lineCaseMap(t, historyRead{ID: id, Class: historyReadStale, Route: route, Issue: "STALE-1", At: t0.Add(time.Duration(2+4*i) * time.Second), Status: 200, NotKnown: notKnown,
			Answer: &historyRouteAnswer{Status: 200, Checks: []historyCheck{lineCaseAfter(sha["M"], "r-stale", sha["X"], c.answer, c.reason)}}})
		read["state_before"], read["state_after"] = c.state, c.state
		reads = append(reads, read)
		log = append(log, lineCaseAccess(historyReadStale, id, fmt.Sprintf("github_calls=0 log_id=s%d", id)))
	}
	record := lineCaseMap(t, window)
	record["reads"] = reads
	main := lineCaseAnswers(historyCaptureMain, map[string]historyRouteAnswer{
		"STALE-1": {Status: 200, Checks: []historyCheck{lineCaseAfter(sha["M"], "r-stale", sha["X"], "at_basis", "")}}})
	h := lineCaseStep(t, map[string]any{resultsHistoryPlanFile: plan, resultsHistoryWindowFile: record, historyAnswersFile(historyCaptureMain): main}, log...)
	if m := wantHistoryState(t, historyMeasuresOf(h), "results.stale_no", measureFail, "a stored stale answer unlike main's"); !strings.Contains(m.Reason, "main's") {
		t.Errorf("results.stale_no names %q, want main's answer", m.Reason)
	}
}

// A default-branch move is examined only by its own result: a read of another issue that carries
// the branch as its basis after the move was stored does not examine it, and a move whose own
// result no read saw leaves the line unmeasured.
func TestAMoveIsExaminedOnlyByItsOwnResult(t *testing.T) {
	t.Parallel()
	plan, sha := historyMovesFixture()
	t0 := histAt
	plan.Schema = 1
	plan.Issues = []historyIssue{{Key: "FED-1", Class: historyClassFed, Repo: "acme/widgets", Moved: true, Capture: true},
		{Key: "OTHER-1", Class: historyClassFed, Repo: "acme/widgets", Complete: true, Capture: true}}
	plan.Window = []historyStep{{At: 0.3, Kind: historyStepPush, Move: &githubfake.Move{Repository: "acme/widgets", Branch: "main", Tip: sha["F1"]}, Issues: []string{"FED-1"}}}
	planned := lineCaseMap(t, plan)
	planned["window"].([]any)[0].(map[string]any)["own"] = map[string]any{"issue": "FED-1", "check": "after", "commit": sha["F1"], "merge": sha["M"], "kind": "move_own"}
	window := historyWindowRecord{Schema: 1,
		Moves: []githubfake.MoveRecord{{Repository: "acme/widgets", Branch: "main", Tip: sha["F1"], At: t0}},
		Steps: []historyStepRun{{Kind: historyStepPush, Repo: "acme/widgets", Branch: "main", Tip: sha["F1"], PushedAt: t0, StoredAt: t0.Add(2 * time.Second)}},
		Reads: []historyRead{{ID: 1, Class: historyReadComplete, Route: historyRouteV1, Issue: "OTHER-1", At: t0.Add(5 * time.Second), Status: 200,
			Answer: &historyRouteAnswer{Status: 200, Checks: []historyCheck{lineCaseAfter(sha["M"], "r-other", sha["T0"], "at_basis", "")}}}}}
	before := lineCaseAnswers(historyCaptureBefore, map[string]historyRouteAnswer{
		"FED-1": {Status: 200, Checks: []historyCheck{lineCaseAfter(sha["M"], "r-fed", sha["F1"], "other_commit", "")}}})
	h := lineCaseStep(t, map[string]any{resultsHistoryPlanFile: planned, resultsHistoryWindowFile: window, historyAnswersFile(historyCaptureBefore): before},
		lineCaseAccess(historyReadComplete, 1, "github_calls=0 log_id=c1"))
	if m := wantHistoryState(t, historyMeasuresOf(h), "results.moves.no_reused", measureUnmeasured, "a move whose own result no read saw"); !strings.Contains(m.Reason, "FED-1") {
		t.Errorf("results.moves.no_reused names %q, want the own result's issue FED-1", m.Reason)
	}
}

// A watch that matches a fixed comparison, which a GET may send, judges nothing: a left-out
// head's comparison watch that matched once does not fail the withheld line.
func TestAWatchOfAComparisonTheGetMayMakeIsNotJudged(t *testing.T) {
	t.Parallel()
	plan, _ := historyMovesFixture()
	plan.Schema = 1
	plan.Issues = []historyIssue{{Key: "LEFT-1", Class: historyClassLeftOut, Repo: "acme/widgets", Pulls: []int{9}, Withheld: true}}
	plan.Heads = []historyHead{{Repo: "acme/widgets", Number: 9, SHA: histLeft, State: "merged", IssueKey: "LEFT-1", IssueClosed: true, Class: historyClassLeftOut}}
	plan.LeftOut = historyLeftOut{Rule: "heads merged over 30 days ago, on closed issues with no explicit link", Issues: 1, Eligible: 1}
	compare, pulls := "withheld-compare acme/widgets#9", "withheld-commit-pulls acme/widgets#9"
	plan.Watches = []githubfake.Rule{
		{ID: compare, Class: historyCompareClass, Repository: "acme/widgets", Names: []string{histLeft}, Match: githubfake.RuleMatchAny},
		{ID: pulls, Class: historyCommitPullsClass, Repository: "acme/widgets", Names: []string{histLeft}},
	}
	planned := lineCaseMap(t, plan)
	planned["issues"].([]any)[0].(map[string]any)["written"] = true
	planned["written"] = map[string]any{"key": "LEFT-1", "repo": "acme/widgets", "number": 9, "sha": histLeft}
	feed := lineCaseMap(t, historyFeedRecord{Schema: 1})
	feed["written"] = []string{"LEFT-1"}
	unknown := &historyRouteAnswer{Status: 200, Checks: []historyCheck{{BlockID: "after", ComparedWith: []historyBasis{}, PassAnswer: "unknown", PassReason: "read_failed"}}}
	window := historyWindowRecord{Schema: 1,
		Rules: map[string]githubfake.RuleCounts{compare: {Matched: 1}, pulls: {}},
		Reads: []historyRead{{ID: 1, Class: historyReadWithheld, Route: historyRouteV1, Issue: "LEFT-1", At: histAt, Status: 200, NotKnown: 1, Answer: unknown},
			{ID: 2, Class: historyReadWithheld, Route: historyRouteV2, Issue: "LEFT-1", At: histAt, Status: 200, NotKnown: 1, Answer: unknown}}}
	var log []string
	for id := int64(1); id <= 2; id++ {
		log = append(log, fmt.Sprintf(`time=2026-12-01T12:10:00.000Z level=INFO msg="dispatch: a results read could not learn a fact its answer rests on" log_id=w%d repository=acme/widgets commit=%s`, id, histLeft),
			lineCaseAccess(historyReadWithheld, id, fmt.Sprintf("github_calls=0 log_id=w%d", id)))
	}
	h := lineCaseStep(t, map[string]any{resultsHistoryPlanFile: planned, resultsHistoryFeedFile: feed, resultsHistoryWindowFile: window,
		historyUnreadFile(historyCaptureHead): histUnreadFacts(historyCaptureHead, nil)}, log...)
	wantHistoryState(t, historyMeasuresOf(h), "results.withheld", measurePass, "a comparison watch that matched once")
}

// A request in a serial capture read's span is charged to the read only where it names the read
// issue's repository and one of its commits or pull requests: another repository's commit-pulls
// read and a hook-delivery read are not charged.
func TestARequestOfAnotherRepositoryIsNotChargedToASerialRead(t *testing.T) {
	t.Parallel()
	plan, _ := historyMovesFixture()
	plan.Schema = 1
	plan.Issues = []historyIssue{{Key: "FED-1", Class: historyClassFed, Repo: "acme/widgets", Pulls: []int{7}, Capture: true}}
	plan.Heads = []historyHead{{Repo: "acme/widgets", Number: 7, SHA: histWhole, State: "open", IssueKey: "FED-1", Class: historyClassFed}}
	empty := historyRouteAnswer{Status: 200, Checks: []historyCheck{}}
	head := lineCaseMap(t, lineCaseAnswers(historyCaptureHead, map[string]historyRouteAnswer{"FED-1": empty}))
	quiet := map[string]int{githubfake.DependencyCI: 0, githubfake.DependencyCommitPulls: 0}
	var reads []any
	for _, r := range []struct {
		id                         int64
		route                      string
		fake                       map[string]int
		beforeFrom, from, to, upTo int64
	}{
		{1, historyRouteV1, map[string]int{githubfake.DependencyCI: 0, githubfake.DependencyCommitPulls: 1}, 10, 12, 15, 17},
		{2, historyRouteV2, quiet, 17, 19, 20, 22},
	} {
		read := lineCaseMap(t, historyRead{ID: r.id, Class: historyReadCapture, Route: r.route, Issue: "FED-1", At: histAt, Status: 200})
		read["fake"], read["baseline"] = r.fake, quiet
		read["serial"] = map[string]any{"bracket": int64(time.Second), "before_from": r.beforeFrom, "from": r.from, "to": r.to, "after_to": r.upTo}
		reads = append(reads, read)
	}
	head["reads"] = reads
	var requests []any
	for seq := int64(11); seq <= 22; seq++ {
		row := map[string]any{"seq": seq, "at": histAt, "class": "POST /app/installations/{installation_id}/access_tokens",
			"path": "/app/installations/1/access_tokens", "dependency": githubfake.DependencyToken}
		switch seq {
		case 13:
			row = map[string]any{"seq": seq, "at": histAt, "class": "GET /repos/{owner}/{repo}/commits/{sha}/pulls", "path": "/repos/acme/gadgets/commits/" + histWhole + "/pulls",
				"dependency": githubfake.DependencyCommitPulls, "repo": "acme/gadgets", "commits": []string{histWhole}}
		case 14:
			row = map[string]any{"seq": seq, "at": histAt, "class": "GET /app/hook/deliveries", "path": "/app/hook/deliveries", "dependency": "other"}
		}
		requests = append(requests, row)
	}
	head["requests"] = requests
	h := lineCaseStep(t, map[string]any{resultsHistoryPlanFile: plan, historyAnswersFile(historyCaptureHead): head})
	wantHistoryState(t, historyMeasuresOf(h), "results.get.sends.commit_pulls", measurePass, "another repository's commit-pulls read in a read's span")
}

// The whole heads' CI subjects the plan expects come from the documents of their issues; each
// route of the head capture must hold each, so a subject one issue's answers lack is missing
// evidence even where another whole head's subject reads clean.
func TestEachExpectedCISubjectMustBeInTheHeadCapture(t *testing.T) {
	t.Parallel()
	document := ":::check{#gate ci_check=\"check-1\" negative_control=\"Break one test and watch check-1 fail.\"}\nThe check-1 run passes at the head.\n:::\n"
	block := regexp.MustCompile(`:::check\{#([^\s}]+)[^}]*ci_check=`).FindStringSubmatch(document)
	if block == nil {
		t.Fatal("the fixture's Verification document holds no check carrying ci_check")
	}
	check := block[1]
	plan, _ := historyMovesFixture()
	plan.Schema = 1
	plan.Verification = document
	w1, w2 := historySHA(31), historySHA(32)
	plan.Issues = []historyIssue{{Key: "FED-1", Class: historyClassFed, Repo: "acme/widgets", CI: true, Document: true, Capture: true},
		{Key: "FED-2", Class: historyClassFed, Repo: "acme/widgets", CI: true, Document: true, Capture: true}}
	plan.Heads = []historyHead{{Repo: "acme/widgets", Number: 7, SHA: w1, State: "open", IssueKey: "FED-1", Class: historyClassFed, CheckRuns: 1, Whole: true},
		{Repo: "acme/widgets", Number: 8, SHA: w2, State: "open", IssueKey: "FED-2", Class: historyClassFed, CheckRuns: 1, Whole: true}}
	planned := lineCaseMap(t, plan)
	var subjects []any
	for _, h := range plan.Heads {
		subjects = append(subjects, map[string]any{"issue": h.IssueKey, "check": check, "repo": h.Repo, "sha": h.SHA})
	}
	planned["ci_subjects"] = subjects
	head := lineCaseAnswers(historyCaptureHead, map[string]historyRouteAnswer{
		"FED-1": {Status: 200, Checks: []historyCheck{{BlockID: check, ComparedWith: []historyBasis{{Kind: "pull_request", Commit: w1}}, PassAnswer: "yes",
			Subjects: []historySubject{{Basis: historyBasis{Kind: "pull_request", Commit: w1}, Answer: "yes", CIState: "pass"}}}}},
		"FED-2": {Status: 200, Checks: []historyCheck{{BlockID: check, ComparedWith: []historyBasis{}, PassAnswer: "no"}}},
	})
	h := lineCaseStep(t, map[string]any{resultsHistoryPlanFile: planned, historyAnswersFile(historyCaptureHead): head})
	if m := wantHistoryState(t, historyMeasuresOf(h), "results.answers.ci_unread_whole_heads", measureUnmeasured, "a whole head's subject the head capture lacks"); !strings.Contains(m.Reason, w2) {
		t.Errorf("results.answers.ci_unread_whole_heads names %q, want the missing subject at %s", m.Reason, w2)
	}
}
