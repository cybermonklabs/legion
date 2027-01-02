//go:build testhooks

package cievents

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubsend"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

type heldRig struct {
	*silentRig
	loop     *heldReads
	revision uint64
}

func newHeldRig(t *testing.T) *heldRig {
	t.Helper()
	rig := &heldRig{silentRig: newSilentRig(t)}
	rig.serves(true)
	rig.step.CountRetryPace, rig.step.CountRetryFor = time.Millisecond, 5*time.Millisecond
	rig.loop = rig.worker()
	rig.loop.answersLast = time.Millisecond
	return rig
}

func (rig *heldRig) worker() *heldReads {
	rig.t.Helper()
	return newHeldReads(rig.step, storetest.Leases(rig.t, rig.pool))
}

func (rig *heldRig) asks(n int, at time.Time) {
	rig.revision++
	rig.requests = []contracts.CIReadRequest{rig.requested(n, headSHA(n), rig.revision, at)}
}

func (rig *heldRig) setClock(at time.Time) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.now = at
}

func (rig *heldRig) wantLoop(what string, at, next time.Time, suites ...int64) {
	rig.t.Helper()
	rig.setClock(at)
	before := len(rig.reads())
	got := rig.loop.pass(rig.t.Context())
	if !got.Equal(next) {
		rig.t.Errorf("%s: the loop looks again at %v, want %v", what, got, next)
	}
	rig.wantLists(what, rig.reads()[before:], suites...)
}

func (rig *heldRig) wantWhole(what string, at time.Time, sha string) {
	rig.t.Helper()
	rig.setClock(at)
	before := len(rig.reads())
	if next := rig.loop.pass(rig.t.Context()); !next.IsZero() {
		rig.t.Errorf("%s: the loop looks again at %v, want no look", what, next)
	}
	if got, want := rig.reads()[before:], threeListReads(sha); !slices.Equal(got, want) {
		rig.t.Fatalf("%s: GitHub gets %v, want one whole read %v\n%s", what, got, want, rig.logs)
	}
}

func (rig *heldRig) wantPass(what string, at time.Time, suites ...int64) {
	rig.t.Helper()
	before := len(rig.questions)
	rig.wantLists(what, rig.passAt(at, time.Minute), suites...)
	if asked := rig.questions[before:]; len(asked) != 0 {
		rig.t.Errorf("%s asks about the suites of %v, want no question", what, asked)
	}
}

func (rig *heldRig) wantLists(what string, got []string, suites ...int64) {
	rig.t.Helper()
	var want []string
	for _, suite := range suites {
		want = append(want, suiteListing(suite))
	}
	if !slices.Equal(got, want) {
		rig.t.Fatalf("%s: GitHub gets %v, want %v\n%s", what, got, want, rig.logs)
	}
}

func (rig *heldRig) first(n int, suite int64) {
	rig.t.Helper()
	began, ended := mins(10), mins(15)
	rig.attempt(attemptSeed{run: suite + 1000, attempt: 1, suite: suite, sha: headSHA(n), status: "completed", startedAt: &began, updatedAt: ended,
		firstStored: began, firstDelivery: &began, lastDeliv: &ended})
	for id := suite*100 + 1; id <= suite*100+3; id++ {
		rig.doneRun(id, suite, headSHA(n), testApp, mins(14))
	}
	rig.doneSuite(suite, headSHA(n), 3, 1, ended)
}

func (rig *heldRig) starts(n int, suite int64, attempt int, at time.Time) {
	rig.t.Helper()
	rig.attempt(attemptSeed{run: suite + 1000, attempt: attempt, suite: suite, sha: headSHA(n), status: "in_progress", startedAt: &at, updatedAt: at,
		firstStored: at, firstDelivery: &at, lastDeliv: &at})
}

func (rig *heldRig) ranJob(n int, suite int64, attempt, job int, at time.Time) {
	rig.t.Helper()
	id := suite*100 + int64(attempt*10+job)
	rig.doneRun(id, suite, headSHA(n), testApp, at)
	rig.job(id, suite+1000, attempt, headSHA(n), "completed", at)
}

func (rig *heldRig) ends(suite int64, attempt int, runAt, suiteAt time.Time) {
	rig.t.Helper()
	ended := runAt
	if suiteAt.Before(ended) {
		ended = suiteAt
	}
	rig.exec(`update ci_workflow_runs set status = 'completed', conclusion = 'success', updated_at = $3, last_delivery_at = $4, last_message_at = $4
		where check_suite_id = $1 and run_attempt = $2`, suite, attempt, ended, runAt)
	rig.exec(`update ci_check_suites set updated_at = $3, completed_attempt = $2, last_delivery_at = $4, last_message_at = $4
		where check_suite_id = $1`, suite, attempt, ended, suiteAt)
}

func (rig *heldRig) again(n int, suite int64, attempt int, end time.Time) {
	rig.t.Helper()
	rig.starts(n, suite, attempt, end.Add(-3*time.Minute))
	rig.ranJob(n, suite, attempt, 3, end.Add(-5*time.Second))
	rig.ends(suite, attempt, end.Add(-time.Second), end)
}

func (rig *heldRig) lists(n int, suite int64, attempt int, at time.Time) {
	var runs []string
	for job := int64(1); job <= 3; job++ {
		runs = append(runs, runJSON(suite*100+int64(attempt*10)+job, suite, testApp, headSHA(n), "completed", "success", at))
	}
	rig.set(suiteListing(suite), needAnswer{status: http.StatusOK, body: listingJSON(runs...)})
}

func (rig *heldRig) unread(suite int64) bool {
	rig.t.Helper()
	var unread bool
	if err := rig.pool.QueryRow(rig.t.Context(), `select exists (select 1 from ci_repair_needs
		where need = 3 and object_id = $1 and (read_at is null or read_at < origin))`, suite).Scan(&unread); err != nil {
		rig.t.Fatal(err)
	}
	return unread
}

func (rig *heldRig) wantHeld(what string, want int) {
	rig.t.Helper()
	for _, share := range []githubsend.Share{heldShare, heldLatelyShare} {
		var recorded int
		if err := rig.pool.QueryRow(rig.t.Context(), `select coalesce(sum(used), 0) from github_send_allowances where share = $1`, share.Key).
			Scan(&recorded); err != nil {
			rig.t.Fatal(err)
		}
		if recorded != want {
			rig.t.Errorf("%s: the loop recorded at most %d requests in %s, want %d", what, recorded, share.Key, want)
		}
	}
}

const (
	pageOfRuns = 1

	secs = time.Second
)

// When only the failed jobs of a suite run again, the loop lists its runs once, 10 seconds after the commit's last
// message, and no pass has to. Each row has its own rig. Controls: the loop leaves a need older than 2 minutes to
// the pass; it publishes a failed list, as the pass does; it reads without its lease; it does not look at what the
// intake has applied; it does not look at what the recovery owes, or at how far the recovery's answers are applied.
//
// The listener's record goes by pull request and Dispatch's by commit, so a pull request opened in the middle of a
// run leaves the listener short of a run that the record holds. No need names that, and the loop reads the commit
// whole, once for a newest message. Controls: a request that no need explains is left to the passes; the passes
// count the loop's read for nothing; a read that the bound stopped counts.
func TestAHeldSuiteIsListedOnceAndAtOnce(t *testing.T) {
	t.Parallel()
	const n, suite = 3001, int64(601)
	end := mins(26)
	row := func(name string, run func(t *testing.T, rig *heldRig)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newHeldRig(t)
			rig.openHead(testRepo, n, headSHA(n))
			rig.first(n, suite)
			run(t, rig)
		})
	}
	for name, last := range map[string][2]time.Time{
		"the suite's end is the last message":        {end.Add(-2 * secs), end},
		"the workflow run's end is the last message": {end, end.Add(-2 * secs)},
	} {
		row(name, func(_ *testing.T, rig *heldRig) {
			rig.starts(n, suite, 2, mins(23))
			rig.ranJob(n, suite, 2, 3, mins(25))
			rig.ends(suite, 2, last[0], last[1])
			rig.asks(n, end.Add(5*secs))
			rig.lists(n, suite, 2, mins(25))
			rig.wantLoop("5 seconds after the last message", end.Add(5*secs), end.Add(10*secs))
			rig.wantLoop("10 seconds after it", end.Add(10*secs), time.Time{}, suite)
			rig.wantHeld("after the list", heldCredentials+pageOfRuns)
			rig.apply()
			if rig.unread(suite) {
				t.Error("the list leaves the suite's need unread")
			}
			rig.requests = nil
			rig.wantPass("the next pass", end.Add(3*time.Minute))
		})
	}
	row("the wake is lost", func(_ *testing.T, rig *heldRig) {
		rig.again(n, suite, 2, end)
		rig.lists(n, suite, 2, mins(25))
		rig.wantPass("a pass before the 2 minutes", end.Add(119*secs))
		rig.wantPass("the pass after them", end.Add(2*time.Minute), suite)
		rig.apply()
		rig.asks(n, end.Add(2*time.Minute))
		rig.wantLoop("a late wake", end.Add(125*secs), end.Add(130*secs))
	})
	row("the list fails", func(t *testing.T, rig *heldRig) {
		rig.again(n, suite, 2, end)
		rig.asks(n, end.Add(5*secs))
		rig.set(suiteListing(suite), needAnswer{status: http.StatusBadGateway, body: `{"message":"Server Error"}`})
		sent := rig.sent()
		rig.wantLoop("the list that fails", end.Add(10*secs), time.Time{}, suite)
		rig.wantHeld("the list that failed", heldCredentials+pageOfRuns)
		if counted := rig.sent() - sent; counted == 0 {
			t.Errorf("the list that failed is not among the requests of %s", RepairCaller)
		}
		if answers := rig.apply(); len(answers) != 0 {
			t.Errorf("the loop published %+v, want nothing of a list that failed", answers)
		}
		for _, line := range []string{errListLeftToThePass.Error(), `"left_to_the_pass":1`} {
			if rig.logs.Lines(line) == "" {
				t.Errorf("no line of the log says %q\n%s", line, rig.logs)
			}
		}
		rig.lists(n, suite, 2, mins(25))
		rig.wantLoop("the same request", end.Add(30*secs), time.Time{})
		rig.asks(n, end.Add(40*secs))
		rig.wantLoop("a new request", end.Add(40*secs), time.Time{})
		rig.requests = nil
		rig.wantPass("the pass after the 2 minutes", end.Add(2*time.Minute), suite)
		rig.apply()
		rig.asks(n, end.Add(125*secs))
		rig.wantLoop("a request after the pass", end.Add(125*secs), end.Add(130*secs))
	})
	row("the kept jobs' runs arrive in the 10 seconds", func(_ *testing.T, rig *heldRig) {
		rig.again(n, suite, 2, end)
		rig.asks(n, end.Add(5*secs))
		rig.wantLoop("before they arrive", end.Add(5*secs), end.Add(10*secs))
		rig.ranJob(n, suite, 2, 1, end.Add(7*secs))
		rig.ranJob(n, suite, 2, 2, end.Add(8*secs))
		rig.wantLoop("after they arrived", end.Add(10*secs), end.Add(18*secs))
		rig.wantHeld("with all runs there", 0)
	})
	row("the intake has not applied all", func(t *testing.T, rig *heldRig) {
		open := func(at *time.Time) {
			rig.exec(`update ci_event_positions set oldest_open_published_at = $2 where durable = $1`, copyPositionKey(cievidence.CopiesStream), at)
		}
		rig.again(n, suite, 2, end)
		rig.asks(n, end.Add(5*secs))
		rig.lists(n, suite, 2, mins(25))
		open(new(end.Add(3 * secs)))
		rig.wantLoop("behind the last message", end.Add(10*secs), end.Add(20*secs))
		open(nil)
		rig.wantLoop("with all applied", end.Add(20*secs), time.Time{}, suite)
	})
	for name, settles := range map[string]bool{"settles it": true, "settles nothing": false} {
		row("the recovery owes a receipt of the commit, and its answer "+name, func(_ *testing.T, rig *heldRig) {
			rig.again(n, suite, 2, end)
			rig.asks(n, end.Add(5*secs))
			rig.lists(n, suite, 2, mins(25))
			rig.receiptOwed(headSHA(n))
			rig.wantLoop("while the recovery reads", end.Add(10*secs), time.Time{})
			over := end.Add(20 * secs)
			if settles {
				rig.settle()
			} else {
				rig.exec(`update ci_receipt_debts set claimed_at = 'infinity', answer_after = $1`, over)
				over = over.Add(rig.step.Waits.W)
				rig.asks(n, over.Add(-secs))
				rig.wantLoop("a second before the wait is over", over.Add(-secs), time.Time{})
			}
			rig.asks(n, over)
			rig.wantLoop("with the answer applied", over, time.Time{}, suite)
			rig.wantHeld("with the answer applied", heldCredentials+pageOfRuns)
		})
	}
	row("two workers wake at once, and attempt 3 follows", func(t *testing.T, rig *heldRig) {
		rig.again(n, suite, 2, end)
		rig.asks(n, end.Add(5*secs))
		rig.lists(n, suite, 2, mins(25))
		other := rig.worker()
		rig.loop.answersLast = time.Hour
		rig.setClock(end.Add(10 * secs))
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		ended := make(chan time.Time, 1)
		var during time.Time
		rig.mu.Lock()
		rig.during = func(string) { during = other.pass(ctx) }
		rig.mu.Unlock()
		go func() { ended <- rig.loop.pass(ctx) }()
		testwait.Eventually(t, "the first worker's list", func() bool { return len(rig.reads()) != 0 && rig.stored() != 0 })
		if lists := rig.reads(); len(lists) != 1 {
			t.Errorf("two workers that wake at once list %v, want one list", lists)
		}
		rig.mu.Lock()
		rig.during = nil
		rig.mu.Unlock()
		if again := end.Add(11 * secs); !during.Equal(again) || !other.pass(ctx).Equal(again) {
			t.Errorf("while the first worker lists and until its answers are applied the other one looks again at %v, want %v", during, again)
		}
		rig.apply()
		if next := testwait.Receive(t, "the end of the first worker's pass", ended); !next.IsZero() {
			t.Errorf("the first worker looks again at %v, want no look", next)
		}
		rig.setClock(end.Add(11 * secs))
		if next, quiet := other.pass(ctx), end.Add(20*secs); !next.Equal(quiet) || len(rig.reads()) != 1 {
			t.Errorf("the other worker looks again at %v after lists %v, want %v and one list", next, rig.reads(), quiet)
		}
		rig.loop.answersLast = time.Millisecond
		third := end.Add(20 * time.Minute)
		rig.again(n, suite, 3, third)
		rig.asks(n, third.Add(5*secs))
		rig.lists(n, suite, 3, third)
		rig.wantLoop("attempt 3, 5 seconds after its last message", third.Add(5*secs), third.Add(10*secs))
		rig.wantLoop("attempt 3, 10 seconds after it", third.Add(10*secs), time.Time{}, suite)
	})
	row("two workflows run again, and one ends 4 minutes later", func(_ *testing.T, rig *heldRig) {
		const late = suite + 1
		rig.first(n, late)
		rig.starts(n, late, 2, mins(24))
		rig.again(n, suite, 2, end)
		rig.lists(n, suite, 2, mins(25))
		last := end.Add(4 * time.Minute)
		for at := end.Add(8 * secs); at.Before(last); at = at.Add(8 * secs) {
			rig.exec(`update ci_workflow_runs set last_delivery_at = $2, last_message_at = $2 where check_suite_id = $1 and run_attempt = 2`, late, at)
			rig.asks(n, at.Add(5*secs))
			rig.wantLoop("between two messages", at.Add(5*secs), at.Add(10*secs))
		}
		rig.ranJob(n, late, 2, 3, last.Add(-4*secs))
		rig.ends(late, 2, last.Add(-secs), last)
		rig.asks(n, last.Add(5*secs))
		rig.lists(n, late, 2, last)
		rig.wantLoop("10 seconds after the last message", last.Add(10*secs), time.Time{}, suite, late)
		rig.wantHeld("both suites", heldCredentials+2*pageOfRuns)
	})
	for name, set := range map[string]func(rig *heldRig){
		"the limit is at 55 percent": func(rig *heldRig) { rig.used = usedCeiling(needsRigLimit) },
		"the limit is unknown":       func(rig *heldRig) { rig.limitsFail = true },
	} {
		row(name, func(t *testing.T, rig *heldRig) {
			set(rig)
			rig.again(n, suite, 2, end)
			rig.asks(n, end.Add(5*secs))
			rig.lists(n, suite, 2, mins(25))
			rig.wantLoop("10 seconds after the last message", end.Add(10*secs), time.Time{})
			if !rig.unread(suite) {
				t.Error("the need does not stay for the pass")
			}
			if !rig.limitsFail {
				return
			}
			rig.mu.Lock()
			rig.limitsFail = false
			rig.mu.Unlock()
			rig.requests = nil
			rig.wantPass("the pass, once the limit is known", end.Add(2*time.Minute), suite)
		})
	}
	first, last := gitHubRun{id: suite + 1000, suite: suite, app: testApp, attempt: 1, status: "completed",
		checks: []gitHubCheck{{suite*100 + 1, "completed", 1}, {suite*100 + 2, "completed", 1}, {suite*100 + 3, "completed", 1}}}, mins(15)
	counted := func(rig *heldRig, want int) {
		rig.t.Helper()
		if stored := rig.silentRig.row(headSHA(n)); stored == nil || stored.wholeReads != want {
			rig.t.Errorf("the row of the commit is %+v, want %d whole reads counted", stored, want)
		}
	}
	row("the record lacks nothing of the first attempt", func(t *testing.T, rig *heldRig) {
		rig.showsCommit(headSHA(n), first)
		rig.asks(n, last)
		rig.wantLoop("5 seconds after the last message", last.Add(5*secs), last.Add(10*secs))
		rig.wantWhole("10 seconds after it", last.Add(10*secs), headSHA(n))
		rig.wantHeld("after the whole read", heldCredentials+leastWholeRequests)
		if answers := rig.apply(); len(answers) != 5 {
			t.Errorf("the loop published %d answers, want the workflow run, the suite and its 3 runs", len(answers))
		}
		counted(rig, 1)
		rig.asks(n, last.Add(30*secs))
		rig.wantLoop("a new request without a new message", last.Add(40*secs), time.Time{})
		other := rig.worker()
		if next := other.pass(t.Context()); !next.IsZero() || len(rig.reads()) != len(threeLists) {
			t.Errorf("another worker looks again at %v after %v, want no look and one whole read", next, rig.reads())
		}
		later := last.Add(5 * time.Minute)
		rig.exec(`update ci_check_suites set last_delivery_at = $2, last_message_at = $2 where check_suite_id = $1`, suite, later)
		rig.asks(n, later)
		rig.wantWhole("10 seconds after a newer message", later.Add(10*secs), headSHA(n))
		counted(rig, 1)
	})
	row("two commits in one look", func(t *testing.T, rig *heldRig) {
		const other = suite + 1
		second := gitHubRun{id: other + 1000, suite: other, app: testApp, attempt: 1, status: "completed",
			checks: []gitHubCheck{{other*100 + 1, "completed", 1}, {other*100 + 2, "completed", 1}, {other*100 + 3, "completed", 1}}}
		rig.openHead(testRepo, n+1, headSHA(n+1))
		rig.first(n+1, other)
		rig.showsCommit(headSHA(n), first)
		rig.showsCommit(headSHA(n+1), second)
		rig.requests = []contracts.CIReadRequest{rig.requested(n, headSHA(n), 1, last), rig.requested(n+1, headSHA(n+1), 2, last)}
		rig.setClock(last.Add(10 * secs))
		rig.loop.pass(t.Context())
		limits := 0
		for _, request := range rig.github.Requests() {
			if request.Path == "/rate_limit" {
				limits++
			}
		}
		if read := rig.reads(); len(read) != 2*len(threeLists) || limits != 1 {
			t.Errorf("the loop sent %v and read the limit %d times, want the lists of both commits and the limit once", read, limits)
		}
	})
	row("the passes go on after the loop's whole read", func(_ *testing.T, rig *heldRig) {
		rig.showsCommit(headSHA(n), first)
		rig.suites[headSHA(n)] = []gitHubSuite{{id: suite, app: testApp, status: "COMPLETED", conclusion: "SUCCESS", at: last}}
		rig.asks(n, last)
		rig.wantWhole("the loop", last.Add(10*secs), headSHA(n))
		rig.apply()
		for minute := 20; minute <= 180; minute += 5 {
			rig.passAt(mins(minute), time.Minute)
			rig.apply()
		}
		counted(rig, wholeReadsPerMessage)
		if got, want := len(rig.reads()), wholeReadsPerMessage*len(threeLists); got != want {
			rig.t.Errorf("GitHub gets %d requests for the lists of the commit, want %d", got, want)
		}
	})
	row("the bound stops the whole read", func(t *testing.T, rig *heldRig) {
		rig.showsCommit(headSHA(n), first)
		runs, page := lanerepair.WorkflowRuns(), needAnswer{status: http.StatusOK, body: `{"workflow_runs":[]}`}
		for at := 1; at <= 9; at++ {
			page.next = at + 1
			rig.set(listRead(runs, headSHA(n), at), page)
		}
		rig.asks(n, last)
		rig.setClock(last.Add(10 * secs))
		if rig.loop.pass(t.Context()); len(rig.reads()) != leastWholeRequests {
			t.Errorf("the loop sent %v, want the %d requests that it recorded", rig.reads(), leastWholeRequests)
		}
		counted(rig, 0)
		rig.showsCommit(headSHA(n), first)
		rig.asks(n, last.Add(20*secs))
		rig.wantWhole("the next request", last.Add(20*secs), headSHA(n))
		counted(rig, 1)
	})
	for name, set := range map[string]func(rig *heldRig){
		"the pull request is closed":                  func(rig *heldRig) { rig.exec(`update pull_request_heads set state = 'closed'`) },
		"the recovery owes a receipt of the commit":   func(rig *heldRig) { rig.receiptOwed(headSHA(n)) },
		"a run of the commit goes on in the record":   func(rig *heldRig) { rig.starts(n, suite+1, 1, mins(14)) },
		"the record lacks a run of the first attempt": func(rig *heldRig) { rig.exec(`update ci_check_suites set latest_check_runs_count = 5`) },
	} {
		row("no whole read: "+name, func(_ *testing.T, rig *heldRig) {
			set(rig)
			rig.asks(n, last)
			rig.wantLoop("10 seconds after the last message", last.Add(10*secs), time.Time{})
			rig.wantHeld("with nothing to read", 0)
		})
	}
	row("the lane does not serve", func(_ *testing.T, rig *heldRig) {
		rig.serves(false)
		rig.again(n, suite, 2, end)
		rig.asks(n, end.Add(5*secs))
		rig.lists(n, suite, 2, mins(25))
		rig.wantLoop("while the legacy readers serve", end.Add(10*secs), time.Time{}, suite)
	})
	row("the lane does not serve, and the record lacks nothing", func(_ *testing.T, rig *heldRig) {
		rig.serves(false)
		rig.showsCommit(headSHA(n), first)
		rig.asks(n, last)
		rig.wantWhole("while the legacy readers serve", last.Add(10*secs), headSHA(n))
	})
	row("the lane was never activated", func(_ *testing.T, rig *heldRig) {
		rig.exec(`delete from ci_lane_controls`)
		rig.again(n, suite, 2, end)
		rig.asks(n, end.Add(5*secs))
		rig.lists(n, suite, 2, mins(25))
		rig.wantLoop("before the first activation", end.Add(10*secs), time.Time{}, suite)
	})
	row("the lane was never activated, and the record lacks nothing", func(_ *testing.T, rig *heldRig) {
		rig.exec(`delete from ci_lane_controls`)
		rig.showsCommit(headSHA(n), first)
		rig.asks(n, last)
		rig.wantWhole("before the first activation", last.Add(10*secs), headSHA(n))
	})
	row("the list has more pages than the record counts", func(t *testing.T, rig *heldRig) {
		rig.again(n, suite, 2, end)
		rig.asks(n, end.Add(5*secs))
		page := func(at int) string {
			return strings.Replace(suiteListing(suite), "page=1", fmt.Sprintf("page=%d", at), 1)
		}
		for at := 1; at <= 5; at++ {
			rig.set(page(at), needAnswer{status: http.StatusOK, body: listingJSON(), next: at + 1})
		}
		rig.setClock(end.Add(10 * secs))
		sent := rig.sent()
		rig.loop.pass(t.Context())
		if all, most := rig.sent()-sent, heldCredentials+pageOfRuns; all > most {
			t.Errorf("the loop sent %d requests, want at most the %d that it recorded: %v", all, most, rig.github.Requests())
		}
		if !rig.unread(suite) {
			t.Error("the need does not stay for the pass")
		}
	})
}

func (rig *heldRig) sent() (n int) {
	for _, request := range rig.github.Requests() {
		if request.Caller == RepairCaller && request.Path != "/rate_limit" {
			n++
		}
	}
	return n
}

func (rig *heldRig) stored() uint64 {
	rig.t.Helper()
	info, err := rig.js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		rig.t.Fatal(err)
	}
	return info.State.Msgs
}

type mayHaveSent struct {
	from, to time.Duration
	requests int
	held     bool
}

func mostIn(window time.Duration, sent []mayHaveSent, held bool) (most int) {
	for _, first := range sent {
		requests := 0
		for _, s := range sent {
			if (s.held || !held) && s.to >= first.to && s.from < first.to+window {
				requests += s.requests
			}
		}
		most = max(most, requests)
	}
	return most
}

type passMoment struct {
	at, lasts  time.Duration
	pass, held bool
}

func drawMoments(draw *rand.Rand) (moments []passMoment) {
	const end = 3 * time.Hour
	fives := func(from, to int) time.Duration { return time.Duration(from+draw.IntN(to-from+1)) * 5 * time.Second }
	var cuts []time.Duration
	for period := time.Duration(0); period < end; period += 5 * time.Minute {
		begins := period + fives(0, 6)
		cuts = slices.DeleteFunc(cuts, func(at time.Duration) bool { return begins-at > CIRepairPassWindow })
		if len(cuts) < 3 && draw.IntN(3) == 0 {
			cut := fives(1, 36)
			moments = append(moments, passMoment{at: begins, lasts: cut, pass: true, held: draw.IntN(2) == 0})
			cuts, begins = append(cuts, begins), begins+cut
		}
		moments = append(moments, passMoment{at: begins, lasts: 5 * time.Minute, pass: true, held: draw.IntN(2) == 0})
	}
	for at := fives(0, 12); at < end; at += fives(2, 24) {
		if !slices.ContainsFunc(moments, func(m passMoment) bool { return m.at == at }) {
			moments = append(moments, passMoment{at: at, held: true})
		}
	}
	slices.SortFunc(moments, func(a, b passMoment) int { return int(a.at - b.at) })
	return moments
}

func (w *world) atOnce(runs ...func()) {
	w.t.Helper()
	tx, err := w.pool.Begin(w.t.Context())
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(w.t.Context())) }()
	if _, err := advisorystore.LockGitHubSendAllowances([]string{passShare.Key}).Exec(w.t.Context(), tx); err != nil {
		w.t.Fatal(err)
	}
	ended := make(chan struct{}, len(runs))
	for _, run := range runs {
		go func() {
			run()
			ended <- struct{}{}
		}()
	}
	testwait.Eventually(w.t, "the pass and the loop to wait for the lock of the count", func() bool {
		select {
		case <-ended:
			w.t.Fatal("a pass or the loop counted without the lock")
		default:
		}
		var waiting int
		if err := tx.QueryRow(w.t.Context(), `select count(*) from pg_locks where locktype = 'advisory' and not granted
			and database = (select oid from pg_database where datname = current_database())`).Scan(&waiting); err != nil {
			w.t.Fatal(err)
		}
		return waiting == len(runs)
	})
	if err := tx.Commit(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
	for range runs {
		testwait.Receive(w.t, "the count of a pass or the loop", ended)
	}
}

func (w *world) passesBack(by time.Duration) {
	w.t.Helper()
	const away = 1_000_000 * time.Hour
	for _, part := range []time.Duration{away, by - away} {
		w.exec(`update github_send_allowances set minute = minute - $1::bigint * interval '1 microsecond'`, part.Microseconds())
	}
}

// The loop's lists count in the bound of the passes. Over drawn histories of three hours no 60 minutes hold more
// than 1,700 requests to one installation, no 5 minutes more than 40 of the loop and no 65 more than 300, wherever
// in its time each request goes out. A pass gets its whole hundred where at most 14 began in 66 minutes. A test
// moves the rows and not the clock, because the count reads the database's. It moves them far away first:
// PostgreSQL checks the key after each row, so in one move a row can take the time of one that is still to move.
// Controls: the pass leaves out the loop's requests; the two count without a lock.
func TestTheHeldReadsAreInsideThePassBound(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	step := w.step()
	clock := func() (at time.Time) {
		if err := w.pool.QueryRow(t.Context(), `select date_trunc('minute', clock_timestamp())`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	var mostHour, mostFive, mostWindow, refused int
	for history := range uint64(4) {
		draw := rand.New(rand.NewPCG(14251, history))
		w.exec(`delete from github_send_allowances`)
		var sent []mayHaveSent
		stood, before := clock(), time.Duration(0)
		for _, moment := range drawMoments(draw) {
			now := clock()
			w.passesBack(moment.at.Truncate(time.Minute) - before.Truncate(time.Minute) - now.Sub(stood))
			stood, before = now, moment.at
			var due []owed
			for suite := range 1 + draw.IntN(4) {
				due = append(due, owed{object: lanerepair.Object{ID: int64(suite), Repo: fmt.Sprintf("acme/%d", draw.IntN(3))},
					requests: []int{1, 1, 1, 2, 5, suiteRunsMaxPages}[draw.IntN(6)]})
			}
			var begun, most int
			var passErr, heldErr error
			pass := func() { begun, passErr = step.recordPass(t.Context()) }
			lists := func() { _, most, heldErr = step.recordHeld(t.Context(), due) }
			switch {
			case moment.pass && moment.held:
				w.atOnce(pass, lists)
			case moment.pass:
				pass()
			default:
				lists()
			}
			if passErr != nil || heldErr != nil {
				t.Fatalf("history %d, %v: record a pass: %v, record lists: %v", history, moment.at, passErr, heldErr)
			}
			if moment.pass {
				inWindow := 1
				for _, s := range sent {
					if !s.held && moment.at-s.from < passShareWindow {
						inWindow++
					}
				}
				switch room := passRoom(0, begun); {
				case room == CIRepairReadsPerPass:
					sent = append(sent, mayHaveSent{from: moment.at, to: moment.at + moment.lasts, requests: room})
				case inWindow <= 14:
					t.Errorf("history %d: the pass at %v may send %d requests, and is number %d in 66 minutes", history, moment.at, room, inWindow)
				default:
					refused++
				}
			}
			if most > 0 {
				sent = append(sent, mayHaveSent{from: moment.at, to: moment.at + heldReadsLast, requests: most, held: true})
			}
		}
		hour, five, window := mostIn(time.Hour, sent, false), mostIn(5*time.Minute, sent, true), mostIn(CIRepairPassWindow, sent, true)
		if hour > CIRepairPassesPerHour*CIRepairReadsPerPass || five > HeldReadsPerFiveMinutes || window > HeldReadsPerPassWindow {
			t.Errorf("history %d: 60 minutes hold up to %d requests, 5 minutes %d and 65 minutes %d of the loop; want at most %d, %d and %d", history,
				hour, five, window, CIRepairPassesPerHour*CIRepairReadsPerPass, HeldReadsPerFiveMinutes, HeldReadsPerPassWindow)
		}
		mostHour, mostFive, mostWindow = max(mostHour, hour), max(mostFive, five), max(mostWindow, window)
	}
	t.Logf("at most %d requests in 60 minutes, %d of the loop in 5 and %d in 65; %d passes refused", mostHour, mostFive, mostWindow, refused)
	if mostHour <= 1600 || mostFive < 38 || mostWindow < 290 || refused == 0 {
		t.Error("the histories do not come near the bounds, so they prove nothing")
	}
}
