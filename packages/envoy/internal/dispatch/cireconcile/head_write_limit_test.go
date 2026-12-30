package cireconcile

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

func (w *slowHeadWriter) RecordHeadStatuses(ctx context.Context, head contracts.CIHead, statuses []contracts.StatusObservation) (bool, error) {
	w.statuses++
	if w.refuse != nil {
		return false, w.refuse
	}
	return w.Writer.RecordHeadStatuses(ctx, head, statuses)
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
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
	h.github.setStatuses(gitHubRepository, headSHA, object{"id": 1, "context": "ci", "state": "success", "created_at": "2026-11-05T03:01:00Z"})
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
	if state, _, _ := h.record(); len(state.Statuses) != 1 {
		t.Errorf("the next pass left statuses %+v, want the head's one", state.Statuses)
	}
}

type stoppedStatusWriter struct {
	Writer
	cancel   context.CancelFunc
	statuses []string
}

func (w *stoppedStatusWriter) RecordHeadStatuses(context.Context, contracts.CIHead, []contracts.StatusObservation) (bool, error) {
	return false, envoybustest.ErrTooLarge
}

func (w *stoppedStatusWriter) RecordStatus(ctx context.Context, observation contracts.StatusObservation) (bool, error) {
	w.statuses = append(w.statuses, observation.Context)
	w.cancel()
	return false, ctx.Err()
}

func TestAStoppedStatusWriteLeavesTheNextStatusUncalled(t *testing.T) {
	t.Parallel()
	h := newHeadBatchRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	writer := &stoppedStatusWriter{Writer: h.writer, cancel: cancel}

	changed, ok := h.r.record(ctx, writer, h.head, headAnswer{
		suites:   []github.CheckSuite{headBatchSuite(100, headSHA, "success")},
		statuses: []github.RepoStatus{headBatchStatus("ci/first", "failure"), headBatchStatus("ci/second", "success")},
	})

	if !changed || ok || len(writer.statuses) != 1 || writer.statuses[0] != "ci/first" {
		t.Fatalf("stopped fallback = changed %v, ok %v, statuses %v; want the runs recorded, not ok, and only ci/first called", changed, ok, writer.statuses)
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
			h.requireBothSuites()
			if state, _, _ := h.record(); state.VerifiedRev < request.Revision {
				t.Fatalf("the next read left the record verified at %d, want the request at %d answered", state.VerifiedRev, request.Revision)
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
