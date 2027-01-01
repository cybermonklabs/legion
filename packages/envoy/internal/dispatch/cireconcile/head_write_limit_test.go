package cireconcile

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type slowSuiteWriter struct {
	Writer
	wait   func(ctx context.Context, write int) error
	writes int
}

func (w *slowSuiteWriter) RecordHeadRuns(ctx context.Context, head contracts.CIHead, runs []contracts.CIObservation) (bool, error) {
	w.writes++
	if err := w.wait(ctx, w.writes); err != nil {
		return false, err
	}
	return w.Writer.RecordHeadRuns(ctx, head, runs)
}

func (w *slowSuiteWriter) RecordHeadEvidence(ctx context.Context, head contracts.CIHead, suites []contracts.CIObservation, statuses []contracts.StatusObservation) (bool, error) {
	w.writes++
	if err := w.wait(ctx, w.writes); err != nil {
		return false, err
	}
	return w.Writer.RecordHeadEvidence(ctx, head, suites, statuses)
}

func (h *harness) slowSuites(wait func(ctx context.Context, write int) error) *slowSuiteWriter {
	h.t.Helper()
	slow := &slowSuiteWriter{wait: wait}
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
	h.slowSuites(func(context.Context, int) error {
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
	slow := h.slowSuites(func(ctx context.Context, _ int) error {
		testwait.Within(ctx.Done(), 5*time.Second)
		return ctx.Err()
	})

	h.pass()

	if slow.writes != 1 {
		t.Errorf("the pass made %d writes of the head's records, want none after the one its limit ended", slow.writes)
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

func TestAHeadWhoseLockEndsDuringItsWriteFailsAndIsReadAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.listHead()
	h.slowSuites(func(ctx context.Context, write int) error {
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
