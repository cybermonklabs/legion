package cireconcile

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

type stuckWorkflowRun struct {
	run       int64
	suite     int64
	updatedAt string
	checks    []stuckCheck
}

type stuckCheck struct {
	name, conclusion string
}

type concludedSuite struct {
	suite, run int64
	check      stuckCheck
}

func TestAHeadWithAWorkflowRunLeftInProgressGetsItsVerifyAnswer(t *testing.T) {
	t.Parallel()
	const answeredPast = "ci verify answered past an open GitHub Actions suite whose runs all completed"
	h := newVerifyHarness(t, verdictAppID)
	merged, moved, open, concluded := head(7010), head(7796), head(2511), head(2513)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.seedHead(gitHubRepository, merged.number, merged.sha, "merged", longAgo)
	h.seedHead(gitHubRepository, moved.number, moved.sha, "open", longAgo)
	h.seedHead(gitHubRepository, open.number, open.sha, "open", longAgo)
	h.seedHead(gitHubRepository, concluded.number, concluded.sha, "open", longAgo)
	pulls := []fakePull{merged, moved, open, concluded}
	stuck := []stuckWorkflowRun{
		{run: 47899819869, suite: 129499110207, updatedAt: "2026-12-07T19:38:06Z", checks: []stuckCheck{{"quality-report", "success"}}},
		{run: 47900314099, suite: 129501895526, updatedAt: "2026-12-07T20:07:18Z", checks: []stuckCheck{{"quality-report", "neutral"}}},
		{run: 47900080474, suite: 129500685725, updatedAt: "2026-12-07T19:40:53Z", checks: []stuckCheck{
			{"reason reminder", "success"}, {"reason reminder", "success"}, {"reason reminder", "success"},
		}},
		{run: 47900099001, suite: 129500699001, updatedAt: "2026-12-07T19:40:53Z", checks: []stuckCheck{{"reason reminder", "success"}}},
	}
	finished := [][]concludedSuite{nil, nil, nil, {
		{suite: 129500699101, run: 47900099101, check: stuckCheck{"ci", "cancelled"}},
		{suite: 129500699201, run: 47900099201, check: stuckCheck{"tests", "failure"}},
	}}
	settled := []struct {
		passed, skipped, failed, cancelled int
		failedChecks                       []string
	}{{passed: 1}, {skipped: 1}, {passed: 1}, {passed: 1, failed: 1, cancelled: 1, failedChecks: []string{"ci", "tests"}}}
	readAt, err := time.Parse(time.RFC3339, "2026-12-11T16:09:00Z")
	if err != nil {
		t.Fatal(err)
	}
	h.clockAt(readAt)

	requests := make([]contracts.CIVerifyRequest, len(pulls))
	settlements := make([]*nats.Subscription, len(pulls))
	for i, pull := range pulls {
		suite := checkSuite(stuck[i].suite, "in_progress", "", actionsApp, stuck[i].updatedAt)
		suite["head_sha"] = pull.sha
		suite["app"] = object{"id": actionsApp, "slug": githubActionsSlug}
		suite["latest_check_runs_count"] = len(stuck[i].checks)
		var runs []object
		for j, check := range stuck[i].checks {
			run := atHead(gitHubRepository, pull.sha, checkRun(stuck[i].run+int64(j)+1, check.name, "completed", check.conclusion, actionsApp, stuck[i].updatedAt))
			run["check_suite"] = object{"id": stuck[i].suite, "head_branch": fmt.Sprintf("topic-%d", pull.number)}
			runs = append(runs, run)
		}
		suites := []object{suite}
		posted := runs
		for _, done := range finished[i] {
			completed := checkSuite(done.suite, "completed", done.check.conclusion, actionsApp, stuck[i].updatedAt)
			completed["head_sha"] = pull.sha
			completed["app"] = object{"id": actionsApp, "slug": githubActionsSlug}
			completed["latest_check_runs_count"] = 1
			suites = append(suites, completed)
			run := atHead(gitHubRepository, pull.sha, checkRun(done.run, done.check.name, "completed", done.check.conclusion, actionsApp, stuck[i].updatedAt))
			run["check_suite"] = object{"id": done.suite, "head_branch": fmt.Sprintf("topic-%d", pull.number)}
			runs = append(runs, run)
		}
		h.github.setCheckRuns(gitHubRepository, pull.sha, runs...)
		h.github.setCheckSuites(gitHubRepository, pull.sha, suites...)
		settlements[i] = h.subscribeTo(pull.number)
		for j, run := range posted {
			h.post("check_run", webhookFor("check_run", run, pull.number), fmt.Sprintf("d%d-%d", i, j))
		}
		conclusion := "success"
		for _, check := range stuck[i].checks {
			if check.conclusion != "success" {
				conclusion = check.conclusion
			}
		}
		local := checkSuite(stuck[i].suite, "completed", conclusion, actionsApp, stuck[i].updatedAt)
		local["head_sha"] = pull.sha
		local["app"] = object{"id": actionsApp, "slug": githubActionsSlug}
		local["latest_check_runs_count"] = len(stuck[i].checks)
		h.post("check_suite", webhookFor("check_suite", local, pull.number), fmt.Sprintf("s%d", i))
	}
	for i, pull := range pulls {
		requests[i] = h.waitForRequestOf(pull.sha, 0)
	}
	movedOn := head(7797)
	h.seedHead(gitHubRepository, moved.number, movedOn.sha, "open", h.databaseTime(0))
	var rowSHA string
	var former bool
	if err := h.pool.QueryRow(h.ctx, `
		select h.head_sha, exists (select 1 from pull_request_item_heads i where i.repo = lower(h.repo) and i.number = h.number and i.head_sha = $3 and i.left_at is not null)
		from pull_request_heads h where h.repo = $1 and h.number = $2
	`, gitHubRepository, moved.number, moved.sha).Scan(&rowSHA, &former); err != nil {
		t.Fatalf("read the row of #%d: %v", moved.number, err)
	}
	if rowSHA != movedOn.sha || former {
		t.Fatalf("the row of #%d holds %s (former head %s listed: %v), want %s with no former head", moved.number, rowSHA, moved.sha, former, movedOn.sha)
	}
	before := h.github.count()

	h.verifyPass()

	if held := h.lines(verifyHeld); len(held) != 0 {
		t.Errorf("the verify pass held %d answers, want none: %v", len(held), held)
	}
	if past := h.lines(answeredPast); len(past) != len(pulls) {
		t.Errorf("the verify pass logged %d lines answering past an open GitHub Actions suite, want one for each of the %d heads: %v", len(past), len(pulls), past)
	}
	for i, pull := range pulls {
		if runs, suites := len(h.github.sincePath(before, runsOf(pull))), len(h.github.sincePath(before, suitesOf(pull))); runs != 1 || suites != 1 {
			t.Errorf("the verify pass read the check runs of #%d %d times and its check suites %d times, want each once", pull.number, runs, suites)
		}
		state := h.stateAt(gitHubRepository, pull.number, pull.sha)
		if state == nil {
			t.Fatalf("the CI bucket holds no record of #%d", pull.number)
		}
		if state.VerifiedRev != requests[i].Revision {
			t.Errorf("the record of #%d has VerifiedRev %d, want its request's revision %d", pull.number, state.VerifiedRev, requests[i].Revision)
		}
		checks := slices.Clone(stuck[i].checks)
		for _, done := range finished[i] {
			checks = append(checks, done.check)
		}
		for _, check := range checks {
			if got := state.Checks[check.name]; got.Status != "completed" || got.Conclusion != check.conclusion {
				t.Errorf("the record of #%d holds %s %s concluded %q, want completed and %q", pull.number, check.name, got.Status, got.Conclusion, check.conclusion)
			}
		}
		if _, err := h.ci.Get(verifyRequestKey(requests[i].Head)); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Errorf("the bucket still holds the verify request of #%d (read: %v), want it answered and deleted", pull.number, err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	renewed := h.waitForRequestOf(concluded.sha, requests[3].Revision)
	h.verifyPass()
	if state := h.stateAt(gitHubRepository, concluded.number, concluded.sha); state == nil || state.VerifiedRev != renewed.Revision {
		t.Fatalf("the record of #%d after the second pass is %+v, want VerifiedRev at its new request's %d", concluded.number, state, renewed.Revision)
	}
	for i, pull := range pulls {
		got := h.settlement(settlements[i], fmt.Sprintf("the listener's settlement of #%d once its request is answered", pull.number))
		want := settled[i]
		if got.Passed.Count != want.passed || got.Skipped.Count != want.skipped || got.Failed.Count != want.failed ||
			got.Cancelled.Count != want.cancelled || len(got.FailingChecks) != want.failed || got.Running.Count != 0 || got.Queued.Count != 0 {
			t.Errorf("the settlement of #%d is %+v, want %d passed, %d skipped, %d failed and %d cancelled, and nothing running or queued",
				pull.number, got, want.passed, want.skipped, want.failed, want.cancelled)
		}
		if failed := got.FailedChecks(); !slices.Equal(failed, want.failedChecks) {
			t.Errorf("the settlement of #%d names the failed checks %q, want %q", pull.number, failed, want.failedChecks)
		}
	}
}
