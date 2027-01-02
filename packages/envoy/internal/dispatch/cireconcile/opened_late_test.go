package cireconcile

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const openingSettlesIn = time.Minute

type openingRig struct {
	*harness
	ci          *cieventstest.Writer
	settlements *nats.Subscription
	from        int
}

func eachOpening(t *testing.T, test func(t *testing.T, o *openingRig)) {
	t.Helper()
	for _, verify := range []bool{true, false} {
		for _, served := range []bool{true, false} {
			t.Run(fmt.Sprintf("verification %t, CI events serve %t", verify, served), func(t *testing.T) {
				t.Parallel()
				o := newOpeningRig(t, verify)
				if served {
					cieventstest.ServeForTest(t, o.pool)
				}
				test(t, o)
			})
		}
	}
}

func newOpeningRig(t *testing.T, verify bool) *openingRig {
	t.Helper()
	h := newHarnessBeforeTheListener(t, verdictAppID)
	h.verify = verify
	h.startListener()
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	return &openingRig{harness: h, ci: cieventstest.New(t, h.pool), settlements: h.subscribe()}
}

func (o *openingRig) pullRequestEvent(state string, reopened bool) {
	o.t.Helper()
	at, read := o.ciClock.Now(), o.databaseTime(0)
	if err := delivery.UpsertPullRequestHead(o.ctx, o.pool, nil, delivery.PullRequestHead{
		Repo: gitHubRepository, Number: 7, HeadSHA: headSHA, HeadRef: "topic-7", BaseRef: "main", State: state,
		AttributionSource: "none", AttributionComplete: true, Title: "the work", URL: "https://github.com/" + gitHubRepository + "/pull/7",
		EventAt: &at, CheckedAt: &read, FromEvent: true, Reopened: reopened, Opened: state == "open" && !reopened,
	}); err != nil {
		o.t.Fatalf("store the pull request's %s event: %v", state, err)
	}
}

func (o *openingRig) now() string {
	return o.ciClock.Now().UTC().Format(time.RFC3339)
}

func (o *openingRig) dispatchTold(w listedWorkflow, pulls ...int64) {
	o.t.Helper()
	o.dispatchToldButTheSuite(w)
	if w.attempt.ended != "" {
		_, suite, _, _ := workflowListing(w)
		o.ci.SuiteObjects(gitHubRepository, headSHA, listsPulls(suite, gitHubRepository, pulls...))
	}
}

func (o *openingRig) dispatchToldButTheSuite(w listedWorkflow) {
	o.t.Helper()
	runs, _, listed, _ := workflowListing(w)
	o.ci.WorkflowRunObjects(gitHubRepository, headSHA, listed)
	if len(runs) > 0 {
		o.ci.RunObjects(gitHubRepository, headSHA, runs...)
	}
}

func (o *openingRig) listenerToldWithNoPullRequest(w listedWorkflow) {
	o.t.Helper()
	fold := func(what string, err error) {
		o.t.Helper()
		if err != nil {
			o.t.Fatalf("record %s of run %d, which names no pull request: %v", what, w.run, err)
		}
	}
	run := startOfWorkflow(w)
	_, err := o.listener.RecordSuiteEventHeld(o.ctx, run)
	fold("the start", err)
	for _, job := range w.attempt.jobs {
		seen := contracts.CIObservation{
			Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA, AppID: contracts.GithubActionsAppID,
			CheckName: job.name, CheckRunID: uint64(job.id), SuiteID: fmt.Sprint(w.suite),
			URL:    fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", gitHubRepository, w.run, job.id),
			Status: "in_progress", StartedAt: job.started, ObservedAt: job.started,
		}
		if job.ended != "" {
			seen.Status, seen.Conclusion, seen.CompletedAt, seen.ObservedAt = "completed", job.conclusion, job.ended, job.ended
		}
		_, err := o.listener.RecordHeld(o.ctx, seen)
		fold(job.name, err)
	}
	if w.attempt.ended == "" {
		return
	}
	_, err = o.listener.RecordHeld(o.ctx, contracts.CIObservation{
		Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA, SuiteID: fmt.Sprint(w.suite), AppID: contracts.GithubActionsAppID,
		Status: "completed", Conclusion: w.attempt.conclusion(), ObservedAt: w.attempt.ended, SuiteLatestRuns: len(w.attempt.jobs),
	})
	fold("the end", err)
	run.RunEndedAt = w.attempt.ended
	_, err = o.listener.RecordSuiteEventHeld(o.ctx, run)
	fold("the end of the workflow run", err)
}

func (o *openingRig) toldWithNoPullRequest(w listedWorkflow) {
	o.t.Helper()
	o.listenerToldWithNoPullRequest(w)
	o.dispatchTold(w)
}

func (o *openingRig) told(w listedWorkflow) {
	o.t.Helper()
	o.workflowDelivered(w)
	o.dispatchTold(w, 7)
}

func branchRun(attempt rerunAttempt) listedWorkflow {
	return listedWorkflow{run: rerunRun, suite: rerunSuite, path: rerunWorkflow, event: "push", attempt: attempt}
}

func pullRequestRun(attempt rerunAttempt) listedWorkflow {
	return listedWorkflow{run: rerunRun + 1, suite: rerunSuite + 1, path: rerunWorkflow, attempt: attempt}
}

func overBeforeTheOpening() listedWorkflow {
	return branchRun(attemptAt(1, "40", "46", jobAt(101, "scan", "failure", "40", "44", false), jobAt(102, "docs", "success", "40", "46", false)))
}

func (o *openingRig) startedNow() listedWorkflow {
	return pullRequestRun(rerunAttempt{number: 1, started: o.now(), jobs: []rerunJob{{name: "unit", id: 201, started: o.now()}}})
}

func (o *openingRig) endedNow(w listedWorkflow) listedWorkflow {
	w.attempt.jobs = slices.Clone(w.attempt.jobs)
	for i := range w.attempt.jobs {
		if w.attempt.jobs[i].ended == "" {
			w.attempt.jobs[i].conclusion, w.attempt.jobs[i].ended = "success", o.now()
		}
	}
	w.attempt.ended = o.now()
	return w
}

func (o *openingRig) wantNext(within time.Duration, want cirecord.RunCounts) {
	o.t.Helper()
	sum, _, published := o.rerunSettlement(o.settlements, within)
	if published && *sum.RunCounts == want {
		return
	}
	first := "nothing"
	if published {
		first = fmt.Sprintf("%+v", *sum.RunCounts)
	}
	if next, after, ever := o.rerunSettlement(o.settlements, 20*time.Minute); ever {
		o.t.Fatalf("within %s came %s; then %+v came %s later, want %+v first", within, first, *next.RunCounts, after, want)
	}
	o.t.Fatalf("within %s came %s, and nothing in 20 minutes after it, want %+v", within, first, want)
}

func (o *openingRig) wantNone(within time.Duration) {
	o.t.Helper()
	o.wantRerunHeld(o.settlements, within)
}

func (o *openingRig) wantWholeReads(openings int) {
	o.t.Helper()
	want := openings
	if o.verify {
		want++
	}
	if asked := len(o.github.sincePath(o.from, checkRunsPath)); asked != want || want == 0 && o.github.count() != o.from {
		o.t.Fatalf("GitHub was asked for the commit's check runs %d times, want %d for its openings and the rest for the listener's own check: %v", asked, openings, o.github.byRoute())
	}
}

func (o *openingRig) everyPassOfTheRepairIsUsed() {
	o.t.Helper()
	if _, err := o.pool.Exec(o.ctx, `insert into github_send_allowances (share, minute, used) values ('ci-repair-passes', date_trunc('minute', clock_timestamp()), 17)`); err != nil {
		o.t.Fatal(err)
	}
}

func (o *openingRig) passesLeaveTheWindow() {
	o.t.Helper()
	if _, err := o.pool.Exec(o.ctx, `update github_send_allowances set minute = minute - interval '66 minutes' where share like 'ci-repair-passes%'`); err != nil {
		o.t.Fatal(err)
	}
}

func (o *openingRig) laneStarted(at string) {
	o.t.Helper()
	if _, err := o.pool.Exec(o.ctx, `update ci_lane_controls set recorded_at = $1::timestamptz`, at); err != nil {
		o.t.Fatal(err)
	}
}

func TestAPullRequestHearsOfARunThatGoesOnWhenItOpens(t *testing.T) {
	t.Parallel()
	eachOpening(t, func(t *testing.T, o *openingRig) {
		lint := jobAt(101, "lint", "failure", "50", "52", false)
		run := branchRun(rerunAttempt{number: 1, started: "2026-11-05T02:50:00Z", jobs: []rerunJob{lint, {name: "unit", id: 102, started: "2026-11-05T02:50:00Z"}}})
		o.workflowsListed(run)
		o.toldWithNoPullRequest(run)
		o.pullRequestEvent("open", false)
		o.wantNone(150 * time.Second)
		run = o.endedNow(run)
		run.attempt.jobs[0].copied, run.attempt.runLost = true, true
		o.workflowsListed(run)
		o.told(run)
		o.wantNext(openingSettlesIn, cirecord.RunCounts{Passed: 1, Failed: 1})
		o.wantWholeReads(0)
	})
}

func TestAPullRequestHearsOfARunThatWasOverWhenItOpensBesideANewOne(t *testing.T) {
	t.Parallel()
	eachOpening(t, func(t *testing.T, o *openingRig) {
		over := overBeforeTheOpening()
		o.toldWithNoPullRequest(over)
		o.pullRequestEvent("open", false)
		o.ciClock.Advance(2 * time.Second)
		newer := o.startedNow()
		o.workflowsListed(over, newer)
		o.told(newer)
		o.wantNone(90 * time.Second)
		newer = o.endedNow(newer)
		o.workflowsListed(over, newer)
		o.told(newer)
		o.wantNext(openingSettlesIn, cirecord.RunCounts{Passed: 2, Failed: 1})
		o.wantWholeReads(0)
	})
}

func TestAPullRequestHearsOfARunThatWasOverWhenItOpens(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		open func(o *openingRig)
		want cirecord.RunCounts
	}{
		{"opened", func(o *openingRig) {
			o.toldWithNoPullRequest(overBeforeTheOpening())
			o.pullRequestEvent("open", false)
		}, cirecord.RunCounts{Passed: 1, Failed: 1}},
		{"reopened, and the listener has no record", func(o *openingRig) {
			o.toldWithNoPullRequest(overBeforeTheOpening())
			o.pullRequestEvent("closed", false)
			o.ciClock.Advance(time.Hour)
			o.pullRequestEvent("open", true)
		}, cirecord.RunCounts{Passed: 1, Failed: 1}},
		{"reopened, and the listener lacks a run", func(o *openingRig) {
			older := pullRequestRun(attemptAt(1, "30", "36", jobAt(201, "unit", "success", "30", "36", false)))
			o.workflowsListed(older)
			o.told(older)
			if sum, _, published := o.rerunSettlement(o.settlements, time.Minute); !published || sum.RunCounts.Passed != 1 {
				o.t.Fatalf("the older run settled as %+v (published %t), want one pass", sum.RunCounts, published)
			}
			o.pullRequestEvent("closed", false)
			o.dispatchTold(overBeforeTheOpening())
			o.ciClock.Advance(time.Hour)
			o.workflowsListed(older, overBeforeTheOpening())
			o.from = o.github.count()
			o.pullRequestEvent("open", true)
		}, cirecord.RunCounts{Passed: 2, Failed: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachOpening(t, func(t *testing.T, o *openingRig) {
				o.workflowsListed(overBeforeTheOpening())
				row.open(o)
				o.wantNone(openingWait - time.Second)
				o.wantNext(20*time.Second, row.want)
				o.wantWholeReads(0)
			})
		})
	}
}

func TestACancelledRunAtTheOpeningIsReplacedByTheNewRunsResult(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		queued bool
	}{
		{"the new run queues a job within the listener's wait", true},
		{"the new run queues no job yet", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachOpening(t, func(t *testing.T, o *openingRig) {
				older := branchRun(rerunAttempt{number: 1, started: "2026-11-05T02:58:00Z", jobs: []rerunJob{{name: "scan", id: 101, started: "2026-11-05T02:58:00Z"}}})
				o.workflowsListed(older)
				o.toldWithNoPullRequest(older)
				o.pullRequestEvent("open", false)
				o.ciClock.Advance(2 * time.Second)
				newer := pullRequestRun(rerunAttempt{number: 1, started: o.now()})
				o.told(newer)
				o.ciClock.Advance(time.Second)
				older.attempt.jobs = []rerunJob{{name: "scan", id: 101, started: "2026-11-05T02:58:00Z", conclusion: "cancelled", ended: o.now()}}
				older.attempt.ended, older.attempt.runLost = o.now(), true
				o.workflowsListed(older, newer)
				o.told(older)
				if row.queued {
					o.ciClock.Advance(3 * time.Second)
					newer.attempt.jobs = []rerunJob{{name: "unit", id: 201, started: o.now()}}
					o.workflowsListed(older, newer)
					o.told(newer)
				} else {
					o.wantNext(openingSettlesIn, cirecord.RunCounts{Cancelled: 1})
					newer.attempt.jobs = []rerunJob{{name: "unit", id: 201, started: o.now()}}
				}
				o.wantNone(90 * time.Second)
				newer = o.endedNow(newer)
				o.workflowsListed(older, newer)
				o.told(newer)
				o.wantNext(openingSettlesIn, cirecord.RunCounts{Passed: 1, Cancelled: 1})
			})
		})
	}
}

func TestAnOpenedPullRequestWhoseRecordLacksASuiteIsReadOnceWithinTheRepairsBound(t *testing.T) {
	t.Parallel()
	for _, used := range []bool{false, true} {
		t.Run(fmt.Sprintf("every pass of the repair used %t", used), func(t *testing.T) {
			t.Parallel()
			eachOpening(t, func(t *testing.T, o *openingRig) {
				if used {
					o.everyPassOfTheRepairIsUsed()
				}
				over := overBeforeTheOpening()
				o.workflowsListed(over)
				o.listenerToldWithNoPullRequest(over)
				o.dispatchToldButTheSuite(over)
				o.pullRequestEvent("open", false)
				o.wantNone(openingWait - time.Second)
				if used {
					o.wantNone(30 * time.Minute)
					if o.github.count() != 0 {
						t.Fatalf("with no pass left GitHub was asked %v, want nothing", o.github.byRoute())
					}
				}
				o.passesLeaveTheWindow()
				o.wantNext(openingLookEvery+20*time.Second, cirecord.RunCounts{Passed: 1, Failed: 1})
				o.wantNone(10 * time.Minute)
				o.wantWholeReads(1)
			})
		})
	}
}

func TestAnOpenedPullRequestWithNoCIIsReadOnceAndAnnouncesNothing(t *testing.T) {
	t.Parallel()
	o := newOpeningRig(t, false)
	o.workflowsListed()
	o.pullRequestEvent("open", false)
	o.wantNone(time.Hour)
	o.wantWholeReads(1)
}

func TestAnOpenedPullRequestWaitsWhileGitHubRefusesAListOfItsCI(t *testing.T) {
	t.Parallel()
	for list, path := range map[string]string{
		"check runs": checkRunsPath, "check suites": checkSuitesPath,
		"commit statuses": "/repos/" + gitHubRepository + "/commits/" + headSHA + "/status", "workflow runs": workflowRunsPath,
	} {
		for _, status := range []int{http.StatusBadGateway, http.StatusForbidden} {
			t.Run(fmt.Sprintf("%s refused with %d", list, status), func(t *testing.T) {
				t.Parallel()
				o := newOpeningRig(t, false)
				over := overBeforeTheOpening()
				o.workflowsListed(over)
				o.listenerToldWithNoPullRequest(over)
				o.dispatchToldButTheSuite(over)
				o.github.answerStatus(path, status)
				o.pullRequestEvent("open", false)
				o.wantNone(openingWait + 10*time.Minute)
				if len(o.github.sincePath(0, path)) == 0 {
					t.Fatalf("GitHub was not asked for the %s: %v", list, o.github.byRoute())
				}
				o.github.answerStatus(path, 0)
				o.passesLeaveTheWindow()
				o.wantNext(20*time.Minute, cirecord.RunCounts{Passed: 1, Failed: 1})
				o.wantNone(10 * time.Minute)
			})
		}
	}
}

func TestASuiteThatNeverEndsIsNotAnnouncedAfterItsPullRequestOpens(t *testing.T) {
	t.Parallel()
	eachOpening(t, func(t *testing.T, o *openingRig) {
		run := branchRun(rerunAttempt{number: 1, started: "2026-11-05T02:50:00Z", jobs: []rerunJob{
			jobAt(101, "lint", "failure", "50", "52", false), {name: "unit", id: 102, started: "2026-11-05T02:50:00Z"},
		}})
		o.workflowsListed(run)
		o.toldWithNoPullRequest(run)
		o.pullRequestEvent("open", false)
		o.wantNone(11 * time.Minute)
		if o.github.count() != 0 {
			t.Fatalf("GitHub was asked %v before the listener asked for the quiet commit, want nothing", o.github.byRoute())
		}
		o.wantNone(20 * time.Minute)
		o.workflowsListed(o.endedNow(run))
		o.wantNext(45*time.Minute, cirecord.RunCounts{Passed: 1, Failed: 1})
	})
}

func TestACommitThatMayBeOlderThanTheLaneIsReadOnce(t *testing.T) {
	t.Parallel()
	eachOpening(t, func(t *testing.T, o *openingRig) {
		o.laneStarted("2026-11-05T02:50:00Z")
		over := overBeforeTheOpening()
		o.listenerToldWithNoPullRequest(over)
		o.pullRequestEvent("open", false)
		o.ciClock.Advance(2 * time.Second)
		newer := o.startedNow()
		o.workflowsListed(over, newer)
		o.told(newer)
		o.wantNone(90 * time.Second)
		newer = o.endedNow(newer)
		o.workflowsListed(over, newer)
		o.told(newer)
		o.wantNext(openingSettlesIn, cirecord.RunCounts{Passed: 2, Failed: 1})
		o.wantWholeReads(1)
	})
}

func TestAShortRunOfACommitOlderThanTheLaneIsCorrectedOnceTheBoundFrees(t *testing.T) {
	t.Parallel()
	o := newOpeningRig(t, false)
	o.laneStarted("2026-11-05T02:50:00Z")
	o.everyPassOfTheRepairIsUsed()
	over := overBeforeTheOpening()
	o.listenerToldWithNoPullRequest(over)
	o.pullRequestEvent("open", false)
	o.ciClock.Advance(2 * time.Second)
	newer := o.endedNow(o.startedNow())
	o.workflowsListed(over, newer)
	o.told(newer)
	o.wantNext(openingSettlesIn, cirecord.RunCounts{Passed: 1})
	o.passesLeaveTheWindow()
	o.wantNext(openingLookEvery+20*time.Second, cirecord.RunCounts{Passed: 2, Failed: 1})
	o.wantWholeReads(1)
}

func TestOneOpeningCostsAsMuchAsOnePassOfTheRepairForTwentyFive(t *testing.T) {
	t.Parallel()
	o := newOpeningRig(t, false)
	for read := range 26 {
		may, err := o.reconciler.takeOpeningRead(o.ctx)
		if err != nil || may != (read < 25) {
			t.Fatalf("read %d of the first pass may go: %t (%v), want the first 25 alone", read+1, may, err)
		}
	}
	var passes int
	if err := o.pool.QueryRow(o.ctx, `select sum(used) from github_send_allowances where share = 'ci-repair-passes'`).Scan(&passes); err != nil || passes != 1 {
		t.Fatalf("25 reads took %d passes of the repair (%v), want 1", passes, err)
	}
	o.reconciler.openingPassAt = o.ciClock.Now()
	o.reconciler.openingRoom = openingRequests
	o.ciClock.Advance(openingPassLasts + time.Second)
	if may, err := o.reconciler.takeOpeningRead(o.ctx); err != nil || may {
		t.Fatalf("a read after the pass's 5 minutes may go: %t (%v), want it to wait for the next pass", may, err)
	}
}

func TestOpeningsWaitBehindTheReadsThatAreOlderThanTheirWait(t *testing.T) {
	t.Parallel()
	asked := func(number string, revision uint64, ago time.Duration) contracts.CIReadRequest {
		return contracts.CIReadRequest{Head: contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: number, SHA: headSHA}, Revision: revision, Created: harnessStart.Add(-ago)}
	}
	r := &Reconciler{now: func() time.Time { return harnessStart }}
	var reads []contracts.CIReadRequest
	for range 200 {
		reads = append(reads, asked("1", 0, time.Minute))
	}
	reads = append(reads, asked("2", 41, time.Second), asked("3", 0, openingWait+time.Minute))
	queue := r.queueRequests([]verifyPlace{{Request: contracts.CIVerifyRequest{Head: asked("4", 0, 0).Head, Revision: 42}, Written: harnessStart}}, reads)
	var order []string
	for _, waiting := range queue.waiting[:4] {
		order = append(order, waiting.head.Number)
	}
	if want := []string{"3", "2", "4", "1"}; !slices.Equal(order, want) {
		t.Fatalf("the queue answers pull requests %v first, want %v: an opening that waited out its time, then what the listener asked, then the new openings", order, want)
	}
}
