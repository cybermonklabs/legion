package cievents

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

type listenerRecord struct {
	test     string
	checks   map[string]cirecord.Check
	statuses map[string]cirecord.Status
}

func listenerChecks(spec map[string][2]string) map[string]cirecord.Check {
	checks := make(map[string]cirecord.Check, len(spec))
	for name, sc := range spec {
		checks[name] = cirecord.Check{CheckRunID: 1, Status: sc[0], Conclusion: sc[1]}
	}
	return checks
}

func (r listenerRecord) state() cirecord.State {
	statuses := maps.Clone(r.statuses)
	maps.DeleteFunc(statuses, func(_ string, status cirecord.Status) bool { return status.State == string(cievidence.StatePending) })
	return cirecord.State{Owner: "example-org", Repo: "example-repo", Number: "42", SHA: "abcdef", Checks: r.checks, Statuses: statuses}
}

func (r listenerRecord) head(verdictApp int64) Head {
	head := Head{Known: true}
	for i, key := range slices.Sorted(maps.Keys(r.checks)) {
		check := r.checks[key]
		name := cmp.Or(check.Name, key)
		app := int64(15368)
		if contracts.ReviewerVerdictDecision(name, strconv.FormatInt(app, 10), strconv.FormatInt(verdictApp, 10)) != contracts.VerdictNotAVerdict {
			app = verdictApp
		}
		head.Runs = append(head.Runs, cievidence.CheckRun{ID: int64(i + 1), Name: name, AppID: app, CheckSuiteID: 1,
			Status: cievidence.RunStatus(check.Status), Conclusion: cievidence.Conclusion(check.Conclusion), URL: check.URL})
	}
	at := time.Date(2026, 11, 17, 6, 1, 0, 0, time.UTC)
	for i, context := range slices.Sorted(maps.Keys(r.statuses)) {
		head.Statuses = append(head.Statuses, cievidence.Status{ID: int64(i + 1), Context: context,
			State: cievidence.StatusState(r.statuses[context].State), CreatedAt: at})
	}
	return head
}

func listenerSets(sum cirecord.Summary) (passed, failed, running []string) {
	passed = slices.Concat(sum.Passed.Checks, sum.Skipped.Checks)
	for _, status := range sum.Statuses {
		if status.State == string(cievidence.StateSuccess) {
			passed = append(passed, status.Context)
		}
	}
	slices.Sort(passed)
	running = slices.Concat(sum.Running.Checks, sum.Queued.Checks)
	slices.Sort(running)
	return passed, sum.FailedChecks(), running
}

// For each record of internal/cistore/render_test.go, a head where one suite holds each name, as
// the listener's record keeps one run of each name, WindowView of the same runs and statuses, as
// Dispatch's record holds them, reads each name as cistore.SummaryOf's settlement groups it: passed
// for a pass or no result (the passed and skipped groups) and a success status; failed for a fail or
// a cancellation (the failed and cancelled groups) and a failed status; running for a run not
// completed (the running and queued groups); and no name not passed, since the record holds no gap.
// A pending status is excepted by name, and read running: the listener keeps a status's terminal
// states alone. render_test.go's statuses name no check run, so a status adds a name of its own; and
// they hold no pending one, so the last record adds ci/pending. Mutants: a no result read as running
// (TestRenderSummaryJSON's docs, lint and review running; fails); a cancellation read as running
// (TestRenderSummaryCancelledAndFailingChecks' cancelled-check running; fails); MergeStatuses passing
// no success status of a name no run decides (TestFailedChecksMatchesTheSummary's ok in no set;
// fails); a pending status read as not running (ci/pending in no set; fails).
func TestTheWindowViewMatchesTheListenersRecordWhereOneSuiteHoldsEachName(t *testing.T) {
	t.Parallel()
	const verdictApp = 777
	example := map[string][2]string{
		"infra-tests":      {"completed", "failure"},
		"build-image":      {"in_progress", ""},
		"snapshots":        {"in_progress", ""},
		"classify":         {"completed", "success"},
		"detect-changes":   {"completed", "success"},
		"review":           {"completed", "success"},
		"auto-approve":     {"completed", "success"},
		"vercel":           {"completed", "success"},
		"pr-checks-result": {"completed", "success"},
		"task-tests":       {"queued", ""},
	}
	skipped := map[string][2]string{}
	for i := range 12 {
		example["skip-"+string(rune('a'+i))] = [2]string{"completed", "skipped"}
		skipped["skip-"+string(rune('a'+i))] = [2]string{"completed", "skipped"}
	}
	words := map[string]cirecord.Check{"unconcluded": {CheckRunID: 100, Status: "completed"}}
	for _, word := range []string{"neutral", "timed_out", "skipped", "success", "failure", "action_required", "startup_failure", "stale", "cancelled"} {
		words["check-"+word] = cirecord.Check{Status: "completed", Conclusion: word}
	}
	classified := map[string]cirecord.Check{}
	for _, row := range [][2]string{
		{"completed", "failure"}, {"completed", "timed_out"}, {"completed", "cancelled"}, {"completed", "action_required"},
		{"completed", "startup_failure"}, {"completed", "stale"}, {"completed", "success"}, {"completed", "neutral"},
		{"completed", "skipped"}, {"completed", "some_future_conclusion"}, {"completed", ""}, {"completed", "pending"},
		{"completed", "waiting"}, {"in_progress", ""}, {"queued", ""}, {"waiting", ""}, {"requested", ""}, {"weird_status", ""},
	} {
		classified[row[0]+"/"+row[1]] = cirecord.Check{Status: row[0], Conclusion: row[1]}
	}
	many := map[string]cirecord.Check{}
	for i := range 150 {
		many[fmt.Sprintf("check-%03d", i)] = cirecord.Check{Status: "completed", Conclusion: "success"}
	}
	many["check-149"] = cirecord.Check{Status: "completed", Conclusion: "failure"}
	many["check-148"] = cirecord.Check{Status: "completed", Conclusion: "cancelled"}
	many["check-147"] = cirecord.Check{Name: "timeout", Status: "completed", Conclusion: "timed_out"}

	for _, record := range []listenerRecord{
		{test: "TestRenderSummaryJSON", checks: listenerChecks(map[string][2]string{
			"infra-tests": {"completed", "failure"},
			"build-image": {"in_progress", ""},
			"snapshots":   {"in_progress", ""},
			"classify":    {"completed", "success"},
			"review":      {"completed", "neutral"},
			"task-tests":  {"queued", ""},
			"docs":        {"completed", "skipped"},
			"lint":        {"completed", "skipped"},
		})},
		{test: "TestRenderSummaryCarriesTheAttemptSetSortedByName", checks: map[string]cirecord.Check{
			"test":  {CheckRunID: 1024, Status: "completed", Conclusion: "success"},
			"build": {CheckRunID: 900, Status: "completed", Conclusion: "success"},
			"lint":  {CheckRunID: 901, Status: "in_progress"},
		}},
		{test: "TestRenderSummaryCarriesEachCheckConclusionWord", checks: words},
		{test: "TestRenderSummaryCarriesEachRunsApp", checks: map[string]cirecord.Check{
			"actions": {CheckRunID: 1, Status: "completed", Conclusion: "success", AppID: "15368"},
			"none":    {CheckRunID: 2, Status: "completed", Conclusion: "success"},
			"zero":    {CheckRunID: 3, Status: "completed", Conclusion: "success", AppID: "0"},
			"padded":  {CheckRunID: 4, Status: "completed", Conclusion: "success", AppID: "015368"},
			"word":    {CheckRunID: 5, Status: "completed", Conclusion: "success", AppID: "app"},
		}},
		{test: "TestRenderSummaryCarriesSnapshot", checks: map[string]cirecord.Check{
			"build": {CheckRunID: 900, Status: "completed", Conclusion: "success", ObservedAt: "2026-09-07T03:00:00Z"},
			"lint":  {CheckRunID: 901, Status: "completed", Conclusion: "failure", ObservedAt: "2026-09-07T03:01:00Z"},
			"test":  {CheckRunID: 902, Status: "in_progress", ObservedAt: "2026-09-07T03:02:00Z"},
		}},
		{test: "TestRenderSummaryMarksOnlyPreviouslyEmittedSettlementSuperseded", checks: listenerChecks(map[string][2]string{"build": {"completed", "success"}})},
		{test: "TestRenderSummarySkippedKeepsAllNames", checks: listenerChecks(skipped)},
		{test: "TestRenderSummaryEmptyGroupsArePresent", checks: listenerChecks(map[string][2]string{"a": {"completed", "success"}, "b": {"completed", "success"}})},
		{test: "TestRenderSummaryIncludesReviewerVerdicts", checks: listenerChecks(map[string][2]string{
			"tester":     {"completed", "success"},
			"architect":  {"completed", "failure"},
			"unit-tests": {"completed", "success"},
		})},
		{test: "TestClassify", checks: classified},
		{test: "TestRenderSummaryCancelledAndFailingChecks", checks: map[string]cirecord.Check{
			"cancelled-check": {CheckRunID: 1, Status: "completed", Conclusion: "cancelled"},
			"failed-check":    {CheckRunID: 2, Status: "completed", Conclusion: "failure", URL: "https://example.test/checks/failed"},
		}},
		{test: "TestRenderSummaryExample", checks: listenerChecks(example)},
		{test: "TestFailedChecksMatchesTheSummary", checks: many, statuses: map[string]cirecord.Status{
			"legacy": {State: "failure"}, "ok": {State: "success"}, "error": {State: "error"}, "ci/pending": {State: "pending"},
		}},
	} {
		t.Run(record.test, func(t *testing.T) {
			t.Parallel()
			head := record.head(verdictApp)
			for _, status := range head.Statuses {
				if slices.ContainsFunc(head.Runs, func(run cievidence.CheckRun) bool { return run.Name == status.Context }) {
					t.Fatalf("the status %s names a check run, which the listener's settlement keeps apart from it: the record cannot be compared", status.Context)
				}
			}
			view := WindowView(head, strconv.Itoa(verdictApp))
			passed, failed, running := listenerSets(cirecord.SummaryOf(record.state()))
			pending := map[string]bool{}
			for context, status := range record.statuses {
				if status.State == string(cievidence.StatePending) {
					pending[context] = true
					if detail, held := view.Running[context]; !held {
						t.Errorf("the pending status %s reads running %q (held %t), want it running", context, detail, held)
					}
				}
			}
			viewRunning := slices.DeleteFunc(slices.Sorted(maps.Keys(view.Running)), func(name string) bool { return pending[name] })
			if got := slices.Sorted(maps.Keys(view.Passed)); !slices.Equal(got, passed) {
				t.Errorf("WindowView passes %v, want the listener's passed %v", got, passed)
			}
			if got := slices.Sorted(maps.Keys(view.Failed)); !slices.Equal(got, failed) {
				t.Errorf("WindowView fails %v, want the listener's failed %v", got, failed)
			}
			if !slices.Equal(viewRunning, running) {
				t.Errorf("WindowView runs %v, pending statuses left out, want the listener's running %v", viewRunning, running)
			}
			if len(view.NotPassed) != 0 {
				t.Errorf("WindowView reads %v not passed, want none of a record with no gap", view.NotPassed)
			}
		})
	}
}
