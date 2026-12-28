package cireconcile

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type slowHeadWriter struct {
	Writer
	wait     func(ctx context.Context, write int) error
	writes   int
	statuses int
}

func (w *slowHeadWriter) RecordHeadRuns(ctx context.Context, head contracts.CIHead, listing cistore.HeadListing) (bool, error) {
	w.writes++
	if err := w.wait(ctx, w.writes); err != nil {
		return false, err
	}
	return w.Writer.RecordHeadRuns(ctx, head, listing)
}

func (w *slowHeadWriter) RecordStatus(ctx context.Context, observation contracts.StatusObservation) (bool, error) {
	w.statuses++
	return w.Writer.RecordStatus(ctx, observation)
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
	h.reconciler.hooks = &passHooks{headLocked: func(string, int, string) {
		early, pushed = h.pushWhileLocked(gitHubRepository, 7, headSHA, "00000000000000000000000000000000000000fe")
	}}
	h.slowHeads(func(context.Context, int) error {
		testwait.Quiet(t, "the push that waits on the head's lock", pushed, time.Second, "the wait is the record that the lock's transaction sits idle for")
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
