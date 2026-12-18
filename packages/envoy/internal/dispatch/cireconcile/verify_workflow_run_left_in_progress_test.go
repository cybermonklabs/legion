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

// stuckWorkflowRun is one GitHub Actions workflow run GitHub left in_progress, as read from
// GitHub at about 16:00Z on 2026-12-11: the run, its check suite and the suite's newest change
// (updated_at), and the completed check runs a step of it posted through the Checks API, each a
// name and its conclusion. The read gave no check run's own completion time; each is taken at the
// suite's newest change, which no completion can follow.
type stuckWorkflowRun struct {
	run       int64
	suite     int64
	updatedAt string
	checks    []stuckCheck
}

type stuckCheck struct {
	name, conclusion string
}

// concludedSuite is a completed check suite of a head, holding one completed check run of the
// suite's own conclusion.
type concludedSuite struct {
	suite, run int64
	check      stuckCheck
}

// A GitHub Actions workflow run can stand in_progress for days, its check suite in_progress
// beside it, while every check run in that suite has completed, and nothing GitHub offers closes
// it. On 2026-12-11 three heads held one such run each, open since 2026-12-07, and the verify loop
// of the time held its answer to each head's verify request while the suite stayed open. This
// replays those three suites on the GitHub stand-in, each on a head of one kind: a merged pull
// request's head (legion #7010, run 47899819869), a head its open pull request moved past (legion
// #7796, which moved on; run 47900314099, its check run neutral), and the current head of an open
// pull request (run 47900080474, three check runs of one name; its pull request had merged by
// then, and no open head of this shape was seen, so it stands for one). The moved-on head's row
// learns another head after the listener asked, and no push names the asked head a former one,
// so the head is read and answered rather than stopped as a former head. A fourth head, open,
// holds a stuck suite of the same shape beside two completed suites: one of a cancelled run, as
// the grading-tools head held one, and one of a failed run. The read of 2026-12-11 gave only that
// run's conclusion, so its name, ids and times are the test's, as are the failed run's.
//
// One verify pass, at 16:09Z, days past each suite's newest change and actionsSuiteQuiet, reads
// each head whole once, keeps each check run's conclusion as GitHub gave it, writes the request's
// revision as the record's VerifiedRev, deletes the request and holds no answer. The listener then
// settles each head on what its record holds, by its own rule: a neutral run counts as skipped, a
// cancelled one as cancelled and a failed one as failed, both of them among its failed checks
// (cistore.Summary.FailedChecks, which a window check stores), and the record keeps one check of
// each name.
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
	// What the listener's settlement of each head counts (classify), from what its record holds.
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
		// No webhook of a concluded suite's run reaches the listener, so the record holds such a run
		// only as the verify read writes it, and a read that wrote it otherwise would show.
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
	}
	for i, pull := range pulls {
		requests[i] = h.waitForRequestOf(pull.sha, 0)
	}
	// The pull request moves on after the listener asked, with no push that lists the asked head.
	movedOn := head(7797)
	h.seedHead(gitHubRepository, moved.number, movedOn.sha, "open", h.databaseTime(0))
	var rowSHA string
	var former bool
	if err := h.pool.QueryRow(h.ctx, `
		select h.head_sha, exists (select 1 from pull_request_former_heads f where f.repo = h.repo and f.number = h.number and f.head_sha = $3)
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
		// A head with no answer would wait for its settlement until the test's give-up.
		t.FailNow()
	}
	// The runs the read brought changed the fourth head's record, so the listener asks again in a
	// new episode, which the next pass answers on a record the read no longer changes.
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
