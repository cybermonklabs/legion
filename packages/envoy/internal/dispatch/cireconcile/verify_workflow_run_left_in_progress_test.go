package cireconcile

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

// stuckWorkflowRun is one GitHub Actions workflow run GitHub left in_progress after the one job in
// it completed, as read from GitHub at 16:09Z on 2026-12-11: the run's id, which stands in for its
// check suite's, the moment it has stood in_progress since, its job's name and when that job
// completed. The read did not name the jobs' conclusions; success stands for them here.
type stuckWorkflowRun struct {
	id          int64
	since       string
	job         string
	completedAt string
}

// A GitHub Actions workflow run can stand in_progress for days after every job in it completed,
// and nothing GitHub offers closes it: on 2026-12-11 three heads held such runs open from
// 2026-12-07, one of them beside a run GitHub held queued with no job, and the verify loop of the
// time held its answer to each head's verify request while the suite stayed open. This replays
// those suites on the GitHub stand-in, each on a head of its own kind: the current head of an open
// pull request (the open legion head), a merged pull request's head (the merged legion head) and a
// head its open pull request moved past (the merged grading-tools head, with its queued run): the
// row of that pull request learns another head after the listener asked, and no push names the
// asked head a former one, so the head is read and answered rather than stopped as a former head.
// One verify pass, read at 16:09Z, reads each head whole once, writes the request's revision as
// the record's VerifiedRev, deletes the request and holds no answer; the listener then settles
// each head on what its record holds, by its own rule.
func TestAHeadWithAWorkflowRunLeftInProgressGetsItsVerifyAnswer(t *testing.T) {
	t.Parallel()
	const answeredPast = "ci verify answered past an open GitHub Actions suite whose runs all completed"
	h := newVerifyHarness(t, verdictAppID)
	open, merged, moved := head(7796), head(7010), head(2511)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.seedHead(gitHubRepository, open.number, open.sha, "open", longAgo)
	h.seedHead(gitHubRepository, merged.number, merged.sha, "merged", longAgo)
	h.seedHead(gitHubRepository, moved.number, moved.sha, "open", longAgo)
	pulls := []fakePull{open, merged, moved}
	stuck := []stuckWorkflowRun{
		{id: 47900314099, since: "2026-12-07T19:23:18Z", job: "quality-report", completedAt: "2026-12-07T20:07:18Z"},
		{id: 47899819869, since: "2026-12-07T19:15:53Z", job: "quality-report", completedAt: "2026-12-07T19:38:06Z"},
		{id: 47900080474, since: "2026-12-07T19:20:03Z", job: "pr-body", completedAt: "2026-12-07T19:45:32Z"},
	}
	readAt, err := time.Parse(time.RFC3339, "2026-12-11T16:09:00Z")
	if err != nil {
		t.Fatal(err)
	}
	h.clockAt(readAt)

	requests := make([]contracts.CIVerifyRequest, len(pulls))
	settlements := make([]*nats.Subscription, len(pulls))
	for i, pull := range pulls {
		suite := checkSuite(stuck[i].id, "in_progress", "", actionsApp, stuck[i].since)
		suite["head_sha"] = pull.sha
		suite["app"] = object{"id": actionsApp, "slug": githubActionsSlug}
		suite["latest_check_runs_count"] = 1
		suites := []object{suite}
		if pull == moved {
			queued := checkSuite(47900080527, "queued", "", actionsApp, "2026-12-07T19:20:04Z")
			queued["head_sha"] = pull.sha
			queued["app"] = object{"id": actionsApp, "slug": githubActionsSlug}
			queued["latest_check_runs_count"] = 0
			suites = append(suites, queued)
		}
		job := atHead(gitHubRepository, pull.sha, checkRun(stuck[i].id+1, stuck[i].job, "completed", "success", actionsApp, stuck[i].completedAt))
		job["check_suite"] = object{"id": stuck[i].id, "head_branch": fmt.Sprintf("topic-%d", pull.number)}
		h.github.setCheckRuns(gitHubRepository, pull.sha, job)
		h.github.setCheckSuites(gitHubRepository, pull.sha, suites...)
		settlements[i] = h.subscribeTo(pull.number)
		h.post("check_run", webhookFor("check_run", job, pull.number), fmt.Sprintf("d%d", i))
	}
	for i, pull := range pulls {
		requests[i] = h.waitForRequestOf(pull.sha, 0)
	}
	// The pull request moves on after the listener asked, with no push that lists the asked head.
	movedOn := head(2512)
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
		if _, err := h.ci.Get(verifyRequestKey(requests[i].Head)); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Errorf("the bucket still holds the verify request of #%d (read: %v), want it answered and deleted", pull.number, err)
		}
	}
	if t.Failed() {
		// A head with no answer would wait for its settlement until the test's give-up.
		t.FailNow()
	}
	for i, pull := range pulls {
		settled := h.settlement(settlements[i], fmt.Sprintf("the listener's settlement of #%d once its request is answered", pull.number))
		if settled.Passed.Count != 1 || settled.Running.Count != 0 {
			t.Errorf("the settlement of #%d is %+v, want its %s passed and nothing running", pull.number, settled, stuck[i].job)
		}
	}
}
