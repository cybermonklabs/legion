package cireconcile

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type slowHeadWriter struct {
	Writer
	wait     func(ctx context.Context, write int) error
	refuse   error
	writes   int
	statuses int
}

func (w *slowHeadWriter) RecordHeadRuns(ctx context.Context, head contracts.CIHead, listing cirecord.HeadListing) (bool, error) {
	w.writes++
	if err := w.wait(ctx, w.writes); err != nil {
		return false, err
	}
	return w.Writer.RecordHeadRuns(ctx, head, listing)
}

func (w *slowHeadWriter) RecordHeadEvidence(ctx context.Context, head contracts.CIHead, suites []contracts.CIObservation, statuses []contracts.StatusObservation) (bool, error) {
	w.statuses++
	if w.refuse != nil {
		return false, w.refuse
	}
	return w.Writer.RecordHeadEvidence(ctx, head, suites, statuses)
}

func (h *harness) slowHeads(wait func(ctx context.Context, write int) error) *slowHeadWriter {
	h.t.Helper()
	slow := &slowHeadWriter{wait: wait}
	bind := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		bound, err := bind()
		slow.Writer = bound
		return slow, err
	}
	h.reconciler.Pool = storetest.Reopened(h.t, &store.Store{Pool: h.pool}, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "400"
	}).Pool
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	h.github.setCheckSuites(gitHubRepository, headSHA,
		checkSuite(900, "completed", "success", githubActionsApp, "2026-11-05T03:01:05Z"),
		checkSuite(902, "completed", "success", githubActionsApp, "2026-11-05T03:01:10Z"))
	return slow
}

func (h *harness) requireBothSuites() {
	h.t.Helper()
	state, _, ok := h.record()
	if !ok || len(state.Suites) != 2 {
		h.t.Fatalf("the head's record holds %+v, want both suites", state.Suites)
	}
}

func TestAHeadsRecordsAreAllWrittenUnderItsLock(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	var pushed <-chan error
	early := false
	setAfterHeadLocked(t, h.reconciler, func(string, int, string) {
		early, pushed = h.pushWhileLocked(gitHubRepository, 7, headSHA, "00000000000000000000000000000000000000fe")
	})
	h.slowHeads(func(context.Context, int) error {
		testwait.Span(t, time.Second, "the lock's transaction has to sit idle past its session's idle_in_transaction_session_timeout, which would end it and let the push through")
		if len(pushed) != 0 || h.advisoryLockWaiters() == 0 {
			t.Fatal("the push no longer waits on the head's lock while the pass writes the head's records")
		}
		return nil
	})

	h.pass()

	if early {
		t.Fatal("the push committed while the pass held the lock of the pull request's head")
	}
	if err := testwait.Receive(t, "the push that waited on the lock", pushed); err != nil {
		t.Fatalf("the push after the records: %v", err)
	}
	h.requireBothSuites()
}

func TestAHeadsRecordsStopAtTheirLimitAndTheNextPassTakesTheHead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.listHead()
	h.reconciler.headWriteLimit = 600 * time.Millisecond
	slow := h.slowHeads(func(ctx context.Context, _ int) error {
		testwait.Within(ctx.Done(), 5*time.Second)
		return ctx.Err()
	})

	h.pass()

	if slow.writes != 1 || slow.statuses != 0 {
		t.Errorf("the pass wrote the head's runs and suites %d times and %d statuses, want nothing after the write its limit ended", slow.writes, slow.statuses)
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Errorf("a head whose records stopped at their limit is stamped read at %s", read)
	}
	if !h.logged("reached its own limit") {
		t.Errorf("the pass did not log that the records reached their limit:\n%s", h.logs.String())
	}

	slow.wait = func(context.Context, int) error { return nil }
	h.reconciler.headWriteLimit = 0
	advance(verifyRetryAfter(1))
	h.pass()
	h.requireBothSuites()
}

func TestAWriteThatItsLimitEndsLeavesAVerifyRequestToTheNextRead(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	advance := h.clockAt(h.ciClock.Now())
	settlements := h.subscribe()
	h.post("check_run", webhookBody("check_run", checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")), "run")
	request := h.waitForRequest(0)
	slow := h.slowHeads(func(ctx context.Context, _ int) error {
		testwait.Within(ctx.Done(), 5*time.Second)
		return ctx.Err()
	})
	h.reconciler.headWriteLimit = 600 * time.Millisecond

	h.verifyPass()

	if state, _, _ := h.record(); slow.writes != 1 || state.VerifiedRev != 0 || len(state.Suites) != 0 {
		t.Fatalf("after %d writes that the limit ended the record is verified at %d and holds the suites %v, want one write, no verification and no suite", slow.writes, state.VerifiedRev, state.Suites)
	}
	h.noSettlement(settlements, "while what GitHub answered is not written")

	slow.wait = func(context.Context, int) error { return nil }
	h.reconciler.headWriteLimit = 0
	advance(verifyRetryAfter(1))
	h.verifyPass()
	h.requireBothSuites()
	if state, _, _ := h.record(); state.VerifiedRev < request.Revision {
		t.Fatalf("the next read left the record verified at %d, want the request at %d answered", state.VerifiedRev, request.Revision)
	}
}

func TestAStatusWriteThatFailsAfterTheRunsLandedLeavesAVerifyRequestToTheNextRead(t *testing.T) {
	t.Parallel()
	for name, refuse := range map[string]error{"cut off": context.DeadlineExceeded, "failed": nats.ErrPermissionViolation} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newVerifyHarness(t, verdictAppID)
			h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
			h.listHead()
			advance := h.clockAt(h.ciClock.Now())
			settlements := h.subscribe()
			posted := checkRun(3, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")
			posted["check_suite"] = object{"id": 899}
			build := inActionsSuite(900, checkRun(1, "build", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
			lint := inActionsSuite(902, checkRun(2, "lint", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
			h.github.setStatuses(gitHubRepository, headSHA, object{"id": 1, "context": "ci", "state": "failure", "created_at": "2026-11-05T03:01:00Z"})
			h.post("check_run", webhookBody("check_run", posted), "run")
			request := h.waitForRequest(0)
			slow := h.slowHeads(func(context.Context, int) error { return nil })
			slow.refuse = refuse
			h.github.setCheckRuns(gitHubRepository, headSHA, posted, build, lint)

			h.verifyPass()

			state, _, _ := h.record()
			if slow.writes != 1 || slow.statuses != 1 || len(state.Suites) != 2 || len(state.Statuses) != 0 || state.VerifiedRev != 0 {
				t.Fatalf("after %d writes of runs and %d of statuses the record holds %d suites and statuses %v and is verified at %d, want one of each, both suites, no status and no verification",
					slow.writes, slow.statuses, len(state.Suites), state.Statuses, state.VerifiedRev)
			}
			if _, err := h.ci.Get(verifyRequestKey(request.Head)); err != nil {
				t.Fatalf("the verify request reads %v, want it held for the next read", err)
			}
			h.noSettlement(settlements, "while the head's failed status is not written")

			slow.refuse = nil
			advance(verifyRetryAfter(1))
			settled := h.settleThroughVerify(settlements)
			if len(settled.Statuses) != 1 || settled.Statuses[0].State != "failure" || settled.Passed.Count != 3 {
				t.Fatalf("the head settled with %+v, want its three passed runs and its failed status", settled)
			}
		})
	}
}

type cutOffHeadWriter struct {
	Writer
	number  string
	cutting *atomic.Bool
	others  *sync.WaitGroup
}

func (w cutOffHeadWriter) RecordHeadRuns(ctx context.Context, head contracts.CIHead, listing cirecord.HeadListing) (bool, error) {
	if !w.cutting.Load() {
		return w.Writer.RecordHeadRuns(ctx, head, listing)
	}
	if head.Number == w.number {
		w.others.Wait()
		return false, context.DeadlineExceeded
	}
	defer w.others.Done()
	return w.Writer.RecordHeadRuns(ctx, head, listing)
}

func TestAWriteCutOffInABatchLeavesOnlyItsOwnHeadToTheNextRead(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	pulls := make([]fakePull, verifyAnswerConcurrency)
	for i := range pulls {
		pulls[i] = head(int64(1301 + i))
		h.seedHead(gitHubRepository, pulls[i].number, pulls[i].sha, "open", longAgo)
	}
	revisions := h.askVerify(h.ciBucket(), pulls...)
	cut := len(pulls) / 2
	cutting, others := &atomic.Bool{}, &sync.WaitGroup{}
	cutting.Store(true)
	others.Add(len(pulls) - 1)
	opened := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		writer, err := opened()
		if err != nil {
			return nil, err
		}
		return cutOffHeadWriter{Writer: writer, number: ciHeadOf(pulls[cut]).Number, cutting: cutting, others: others}, nil
	}

	h.verifyPass()

	for i, pull := range pulls {
		var verified uint64
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state != nil {
			verified = state.VerifiedRev
		}
		_, asked := h.ci.Get(verifyRequestKey(ciHeadOf(pull)))
		_, failed := h.reconciler.heldFailure(&h.reconciler.verifyFailed, verifyHeadKey(ciHeadOf(pull)))
		if i == cut {
			if verified != 0 || asked != nil || !failed {
				t.Errorf("the head whose write was cut off is verified at %d, its request reads %v and its failure is remembered %v, want no verification, the request held and one failure", verified, asked, failed)
			}
			continue
		}
		if verified != revisions[i] || !errors.Is(asked, nats.ErrKeyNotFound) || failed {
			t.Errorf("#%d beside the cut-off head is verified at %d, its request reads %v and its failure is remembered %v, want its request at %d answered and no failure", pull.number, verified, asked, failed, revisions[i])
		}
	}

	cutting.Store(false)
	advance(verifyRetryAfter(1))
	h.verifyPass()
	if state := h.stateAt(gitHubRepository, pulls[cut].number, pulls[cut].sha); state == nil || state.VerifiedRev != revisions[cut] {
		t.Fatalf("the next read left the cut-off head's record at %+v, want its request at %d answered", state, revisions[cut])
	}
}

func TestAHeadWhoseLockEndsDuringItsWriteFailsAndIsReadAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.listHead()
	h.slowHeads(func(ctx context.Context, write int) error {
		if write > 1 {
			return nil
		}
		var ended int
		if err := h.pool.QueryRow(ctx, `
			select count(*) filter (where pg_terminate_backend(pid, 5000)) from pg_stat_activity
			where datname = current_database() and state = 'idle in transaction'
		`).Scan(&ended); err != nil || ended != 1 {
			t.Errorf("end the session that holds the head's lock: %d ended, %v", ended, err)
		}
		return nil
	})

	h.pass()

	h.requireBothSuites()
	if line := h.passLine(); number(t, line, "heads_failed") != 1 {
		t.Fatalf("the pass whose lock ended during the write is %v, want the head counted failed", line)
	}
	if !h.logged("ci reconcile did not hold the lock of the pull request's head through the write of a head it read") {
		t.Errorf("the pass did not log that the lock ended:\n%s", h.logs.String())
	}

	advance(verifyRetryAfter(1))
	h.pass()

	if line := h.passLine(); number(t, line, "heads") != 1 || number(t, line, "heads_failed") != 0 {
		t.Fatalf("the pass after the wait is %v, want the head read again and nothing failed", line)
	}
	h.requireBothSuites()
}
