package cireconcile

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type connectionCut struct {
	name    string
	refused bool
}

var connectionCuts = []connectionCut{
	{name: "a write refused while its connection is down", refused: true},
	{name: "a write whose reply the cut lost"},
}

type headLockCut struct {
	h       *harness
	hold    *testnats.ReplyHold
	locked  chan *testnats.HeldReplies
	proceed chan struct{}
}

func newHeadLockCut(t *testing.T) *headLockCut {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	h := newLossHarness(t, hold.URL())
	return &headLockCut{h: h, hold: hold, locked: make(chan *testnats.HeldReplies, 1), proceed: make(chan struct{})}
}

func recordReadOf(pull fakePull) string {
	return "$JS.API.DIRECT.GET.KV_" + bus.CIStateBucket + ".$KV." + bus.CIStateBucket + "." +
		cistore.Key(gitHubOwner, gitHubName, strconv.FormatInt(pull.number, 10), pull.sha)
}

func (l *headLockCut) reached(cut connectionCut, subject string) {
	if cut.refused {
		l.locked <- nil
		<-l.proceed
		return
	}
	l.locked <- l.hold.Hold(subject)
}

func (l *headLockCut) arm(cut connectionCut, pull fakePull) {
	armed := false
	l.h.reconciler.hooks = &passHooks{headLocked: func(_ string, _ int, sha string) {
		if sha != pull.sha || armed {
			return
		}
		armed = true
		l.reached(cut, recordReadOf(pull))
	}}
}

const (
	workflowRunsWrite = "the workflow runs"
	checkRunsWrite    = "the check runs"
	suiteWrite        = "a check suite"
	statusWrite       = "a commit status"
	answerWrite       = "the verify answer"
)

type cutWriter struct {
	Writer
	sha    string
	at     string
	reach  func()
	lost   func()
	writes []string
}

func (l *headLockCut) armAt(write string, cut connectionCut, pull fakePull, subject string) *cutWriter {
	writer := &cutWriter{sha: pull.sha, at: write, reach: func() { l.reached(cut, subject) }}
	open := l.h.reconciler.Open
	l.h.reconciler.Open = func() (Writer, error) {
		bound, err := open()
		if err != nil {
			return nil, err
		}
		writer.Writer = bound
		return writer, nil
	}
	return writer
}

func (w *cutWriter) wrote(sha, write string) {
	if sha != w.sha {
		return
	}
	w.writes = append(w.writes, write)
	if write == w.at {
		w.at = ""
		w.reach()
	}
}

func (w *cutWriter) RecordWorkflowRuns(ctx context.Context, head contracts.CIHead, runs []contracts.SuiteEventObservation, suites []string) (bool, error) {
	w.wrote(head.SHA, workflowRunsWrite)
	return w.Writer.RecordWorkflowRuns(ctx, head, runs, suites)
}

func (w *cutWriter) RecordHeadRuns(ctx context.Context, head contracts.CIHead, runs []contracts.CIObservation) (bool, error) {
	w.wrote(head.SHA, checkRunsWrite)
	changed, err := w.Writer.RecordHeadRuns(ctx, head, runs)
	if err != nil && w.lost != nil {
		w.lost()
	}
	return changed, err
}

func (w *cutWriter) RecordSuite(ctx context.Context, suite contracts.CIObservation) (bool, error) {
	w.wrote(suite.SHA, suiteWrite)
	return w.Writer.RecordSuite(ctx, suite)
}

func (w *cutWriter) RecordStatus(ctx context.Context, status contracts.StatusObservation) (bool, error) {
	w.wrote(status.SHA, statusWrite)
	return w.Writer.RecordStatus(ctx, status)
}

func (w *cutWriter) MarkVerified(ctx context.Context, head contracts.CIHead, revision uint64, stream int64) (bool, error) {
	w.wrote(head.SHA, answerWrite)
	return w.Writer.MarkVerified(ctx, head, revision, stream)
}

func (l *headLockCut) cut(t *testing.T) {
	t.Helper()
	held := testwait.Receive(t, "the pass to take the lock of the pull request's head", l.locked)
	if held != nil {
		testwait.Receive(t, "the hold to withhold the read of the record written under the lock", held.Withheld())
	}
	l.hold.Cut()
	conn := l.h.bus.Connection()
	testwait.Until(t, "nats.go to read the connection down through the cut", func() (string, bool) {
		return conn.Status().String(), !conn.IsConnected()
	})
	close(l.proceed)
}

func (l *headLockCut) leases(t *testing.T) (pass, probe duty.Leases) {
	t.Helper()
	callers, err := l.h.pool.Leases()
	if err != nil {
		t.Fatalf("the lease pool: %v", err)
	}
	if pass, err = callers.For("CI pass under test"); err != nil {
		t.Fatalf("reserve the pass's caller of the lease pool: %v", err)
	}
	if probe, err = callers.For("CI pass's second taker"); err != nil {
		t.Fatalf("reserve the second taker's caller of the lease pool: %v", err)
	}
	return pass, probe
}

func (l *headLockCut) endedInTheOutage(t *testing.T, passed <-chan struct{}, probe duty.Leases, lease string) {
	t.Helper()
	testwait.Receive(t, "the pass whose write met its connection down to end while the connection is down", passed)
	if l.h.bus.Connection().IsConnected() {
		t.Fatal("the connection was back before the pass ended; the row needs the pass's end inside the outage")
	}
	if ran := duty.Exclusive(l.h.ctx, nil, probe, lease, time.Time{}, 0, func(context.Context) {}); !ran {
		t.Fatalf("another taker could not take the %s lease once the pass had ended, the connection still down", lease)
	}
	if l.h.bus.Connection().IsConnected() {
		t.Fatal("the connection was back before the second taker took the lease; the row needs that take inside the outage")
	}
}

func (l *headLockCut) writeHeadInTheOutage(t *testing.T, pull fakePull, before, after string) {
	t.Helper()
	if err := l.h.pushTo(gitHubRepository, pull.number, before, after); err != nil {
		t.Fatalf("the write of #%d's head while the connection was down: %v", pull.number, err)
	}
	if l.h.bus.Connection().IsConnected() {
		t.Fatal("the connection was back before the head's write committed; the row needs that commit inside the outage")
	}
}

func (l *headLockCut) restore(t *testing.T) {
	t.Helper()
	l.hold.Restore()
	conn := l.h.bus.Connection()
	testwait.Until(t, "nats.go to read the connection up once the cut was restored", func() (string, bool) {
		return conn.Status().String(), conn.IsConnected()
	})
}

func TestARecordWriteThatMeetsItsConnectionDownEndsThePassAndFreesItsLease(t *testing.T) {
	t.Parallel()
	pull := head(46)
	for _, cut := range connectionCuts {
		t.Run(cut.name, func(t *testing.T) {
			t.Parallel()
			for _, row := range []struct {
				name          string
				before, after string
				moved         bool
			}{
				{name: "a push that moves the head", before: pull.sha, after: head(4646).sha, moved: true},
				{name: "a write of the head at the same commit", before: "", after: pull.sha},
			} {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					l := newHeadLockCut(t)
					h := l.h
					leases, probe := l.leases(t)
					h.startListener()
					h.besideAListenerThatMarksRecords()
					instance := registerProcess(t, h.pool, 0)
					h.reconciler.Instance = func() string { return instance }
					h.listHeads(pull)
					pushed := fakePull{number: pull.number, sha: row.after}
					for _, at := range []fakePull{pull, pushed} {
						h.github.setCheckRuns(gitHubRepository, at.sha, runAt(at, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
					}
					l.arm(cut, pull)
					passed := make(chan struct{})
					go func() {
						defer close(passed)
						duty.Exclusive(h.ctx, nil, leases, Lease, time.Time{}, 0, h.reconciler.Pass)
					}()

					l.cut(t)
					l.endedInTheOutage(t, passed, probe, Lease)
					if passes := recent(t, h.pool); len(passes) != 1 || passes[0].State != outcomeCancelled {
						t.Fatalf("the rows of the passes are %+v, want one that reads %q: the write that met its connection down cut the pass short", passes, outcomeCancelled)
					}
					for key, wait := range h.reconciler.headWaits {
						if wait.failures != 0 {
							t.Fatalf("the pass counted the write that met its connection down as %d failed reads of %v", wait.failures, key)
						}
					}
					l.writeHeadInTheOutage(t, pull, row.before, row.after)
					l.restore(t)
					if _, err := h.pool.Exec(h.ctx, `update pull_request_heads set event_at = $3 where repo = $1 and number = $2`,
						gitHubRepository, pull.number, longAgo); err != nil {
						t.Fatalf("move the event of #%d's head back past the grace: %v", pull.number, err)
					}
					h.reconciler.Pass(h.ctx)

					if state := h.stateAt(gitHubRepository, pushed.number, pushed.sha); state == nil || state.Checks["ci-ok"].Conclusion != "success" {
						t.Fatalf("the record of the head %s is %+v, want ci-ok's success written by the pass after the connection was back", pushed.sha, state)
					}
					if row.moved {
						h.requireFormerHead(gitHubRepository, pull.number, pull.sha)
						if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state != nil {
							t.Fatalf("a pass wrote a record of the head its pull request left during the outage: %+v", state)
						}
					}
				})
			}
		})
	}
}

func (h *harness) settleEndsTheRequest(repository string, pull fakePull) {
	h.t.Helper()
	if err := delivery.ClearCIWholeRead(h.ctx, h.pool, repository, int(pull.number), pull.sha); err != nil {
		h.t.Fatalf("clear the request of %s#%d as a settle clears it: %v", repository, pull.number, err)
	}
}

func (h *harness) workflowRunDelivered(pull fakePull) {
	h.t.Helper()
	if err := h.listener.RecordSuiteEvent(h.giveUp, contracts.SuiteEventObservation{
		Owner: gitHubOwner, Repo: gitHubName, Number: strconv.FormatInt(pull.number, 10), SHA: pull.sha, SuiteID: "900", Event: "pull_request",
		Path: ".github/workflows/ci.yaml", RunID: "4866812969001", Attempt: 1, RunStartedAt: "2026-11-05T02:59:00Z",
	}); err != nil {
		h.t.Fatalf("the workflow_run delivery of #%d: %v", pull.number, err)
	}
}

func (h *harness) answersTwoSuites(pull fakePull) {
	h.github.setCheckRuns(gitHubRepository, pull.sha, actionsRun(pull, 1, "ci-ok"))
	h.github.setWorkflowRuns(gitHubRepository, pull.sha, ciRun())
	h.github.setCheckSuites(gitHubRepository, pull.sha,
		atHead(gitHubRepository, pull.sha, checkSuite(900, "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")),
		atHead(gitHubRepository, pull.sha, checkSuite(901, "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
}

func TestAHeadsWritesStopAtTheOneThatMetItsConnectionDown(t *testing.T) {
	t.Parallel()
	refused, lost := connectionCuts[0], connectionCuts[1]
	pull := head(47)
	for _, row := range []struct {
		at        string
		cut       connectionCut
		delivered bool
		writes    []string
		records   float64
	}{
		{at: workflowRunsWrite, cut: refused, writes: []string{workflowRunsWrite}},
		{at: workflowRunsWrite, cut: lost, writes: []string{workflowRunsWrite}},
		{at: checkRunsWrite, cut: lost, writes: []string{workflowRunsWrite, checkRunsWrite}, records: 1},
		{at: suiteWrite, cut: lost, writes: []string{workflowRunsWrite, checkRunsWrite, suiteWrite}, records: 1},
		{at: statusWrite, cut: lost, writes: []string{workflowRunsWrite, checkRunsWrite, suiteWrite, suiteWrite, statusWrite}, records: 1},
		{at: suiteWrite, cut: lost, delivered: true, writes: []string{checkRunsWrite, suiteWrite}, records: 1},
		{at: statusWrite, cut: lost, delivered: true, writes: []string{checkRunsWrite, suiteWrite, suiteWrite, statusWrite}, records: 1},
	} {
		name := row.at + ", " + row.cut.name
		if row.delivered {
			name += ", of a record a workflow_run delivery made"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newHeadLockCut(t)
			h := l.h
			leases, probe := l.leases(t)
			h.startListener()
			h.besideAListenerThatMarksRecords()
			h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
			h.listHeads(pull)
			h.answersTwoSuites(pull)
			if row.delivered {
				h.workflowRunDelivered(pull)
			}
			h.github.setStatuses(gitHubRepository, pull.sha,
				object{"id": 1, "context": "ci/lint", "state": "success", "created_at": "2026-11-05T03:01:00Z"},
				object{"id": 2, "context": "ci/docs", "state": "success", "created_at": "2026-11-05T03:01:00Z"})
			writer := l.armAt(row.at, row.cut, pull, recordReadOf(pull))
			passed := make(chan struct{})
			go func() {
				defer close(passed)
				duty.Exclusive(h.ctx, nil, leases, Lease, time.Time{}, 0, h.reconciler.Pass)
			}()

			l.cut(t)
			l.endedInTheOutage(t, passed, probe, Lease)
			if !slices.Equal(writer.writes, row.writes) {
				t.Fatalf("the pass whose write of %s met its connection down made the head's writes %q, want %q and none after it", row.at, writer.writes, row.writes)
			}
			if wait, held := h.reconciler.headWaits[headKey{repo: gitHubRepository, number: int(pull.number), sha: pull.sha}]; held {
				t.Fatalf("the pass whose write met its connection down left the head the wait %+v, want none", wait)
			}
			if lines := h.lines("ci reconcile pass"); len(lines) == 0 || lines[len(lines)-1]["records"] != row.records {
				t.Fatalf("the pass whose write of %s met its connection down logged the lines %v, want the last to count %v changed records", row.at, lines, row.records)
			}
			if read, asked := h.ciReadSHA(gitHubRepository, pull.number), h.wholeReadAsked(pull); read != "" || asked != pull.sha {
				t.Fatalf("the pass whose write of %s met its connection down left the head read at %q and a whole read asked of %q, want it unread and asked", row.at, read, asked)
			}
			sent := h.github.count()
			h.reconciler.Pass(h.ctx)
			if again := h.github.count(); again != sent {
				t.Fatalf("a pass while the connection was still down sent GitHub %d requests, want none", again-sent)
			}
			h.settleEndsTheRequest(gitHubRepository, pull)

			l.restore(t)
			h.reconciler.Pass(h.ctx)
			state := h.stateAt(gitHubRepository, pull.number, pull.sha)
			if state == nil || state.Checks["ci-ok"].Conclusion != "success" || !state.SuiteFacts["900"].Known() || len(state.Suites) != 2 || len(state.Statuses) != 2 {
				t.Fatalf("the head's record is %+v, want its run, its workflow run's facts, both suites and both statuses written by the pass after the connection was back", state)
			}
			if row, asked := h.ciRow(gitHubRepository, pull.number), h.wholeReadAsked(pull); !row.expires.Valid || row.passed || asked != "" {
				t.Fatalf("the pass that wrote the head whole left its row %+v and a whole read asked of %q, want its deadline ahead and none asked", row, asked)
			}
		})
	}
}

type failingOnce struct {
	Writer
	sha    string
	failed bool
}

func (w *failingOnce) RecordSuite(ctx context.Context, suite contracts.CIObservation) (bool, error) {
	if suite.SHA == w.sha && !w.failed {
		w.failed = true
		return false, errors.New("the row's bucket failed this write")
	}
	return w.Writer.RecordSuite(ctx, suite)
}

func TestAHeadOneOfWhoseWritesFailedIsReadWholeAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.reconciler.passClock = clocktest.New(harnessStart)
	h.besideAListenerThatMarksRecords()
	pull := head(55)
	h.listHeads(pull)
	h.answersTwoSuites(pull)
	h.workflowRunDelivered(pull)
	failing, open := &failingOnce{sha: pull.sha}, h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		writer, err := open()
		failing.Writer = writer
		return failing, err
	}

	h.pass()
	if state := h.stateAt(gitHubRepository, pull.number, pull.sha); !failing.failed || state == nil || len(state.Checks) != 1 || len(state.Suites) != 1 {
		t.Fatalf("after the pass whose suite write failed (%t) the head's record is %+v, want its run and the one suite that landed", failing.failed, state)
	}
	h.settleEndsTheRequest(gitHubRepository, pull)
	h.advanceSummaryTo(h.ciClock.Now().Add(verifyRetryAfter(1)))
	h.pass()
	if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || len(state.Suites) != 2 || h.wholeReadAsked(pull) != "" {
		t.Fatalf("after the pass at the failed head's wait its record is %+v and a whole read is asked of %q, want both suites and no request", state, h.wholeReadAsked(pull))
	}
}

func TestALossBeforeTheEndOfItsRequestsTimeEndsTheVerifyPassAndCountsNoFailedAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, unanswered string
		ask              func(h *harness, pull fakePull)
		failed           func(r *Reconciler) map[string]verifyFailure
	}{
		{
			"a verify request", "ci verify did not answer a verify request",
			func(h *harness, pull fakePull) {
				h.requestVerify(contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: strconv.FormatInt(pull.number, 10), SHA: pull.sha})
			},
			func(r *Reconciler) map[string]verifyFailure { return r.verifyFailed },
		},
		{
			"a read request", "ci verify did not answer a read request", (*harness).writeReadRequest,
			func(r *Reconciler) map[string]verifyFailure { return r.readFailed },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			l := newHeadLockCut(t)
			h := l.h
			h.startListener()
			h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
			pull, behind := head(53), head(54)
			for _, at := range []fakePull{pull, behind} {
				h.seedHead(gitHubRepository, at.number, at.sha, "open", longAgo)
				h.github.setCheckRuns(gitHubRepository, at.sha, runAt(at, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
				row.ask(h, at)
			}
			l.armAt(checkRunsWrite, connectionCuts[1], pull, recordReadOf(pull)).lost = func() { h.bound.Advance(verifyRequestTimeout) }
			verified := make(chan struct{})
			go func() {
				defer close(verified)
				h.reconciler.Verify(h.ctx)
			}()

			l.cut(t)
			testwait.Receive(t, "the verify pass whose write met its connection down to end", verified)
			if now := h.bound.Now(); !now.Equal(harnessStart.Add(verifyRequestTimeout)) {
				t.Fatalf("the pass's clock stands at %s, want the request's end at %s, moved there between the loss and its return", now, harnessStart.Add(verifyRequestTimeout))
			}
			for key, failed := range row.failed(h.reconciler) {
				if failed.failures != 0 {
					t.Fatalf("the verify pass counted the write that met its connection down as %d failed answers of %s", failed.failures, key)
				}
			}
			if h.logged(row.unanswered) {
				t.Fatalf("the verify pass logged %q of a request whose write met its connection down:\n%s", row.unanswered, h.logs)
			}
			if reads := h.github.sincePath(0, runsOf(behind)); len(reads) != 0 {
				t.Fatalf("the verify pass whose write met its connection down went on and read the head behind it %d times, want the pass ended", len(reads))
			}

			l.restore(t)
			h.advanceSummaryTo(h.ciClock.Now().Add(ReadRequestInterval))
			h.reconciler.Verify(h.ctx)
			for _, at := range []fakePull{pull, behind} {
				if state := h.stateAt(gitHubRepository, at.number, at.sha); state == nil || state.Checks["ci-ok"].Conclusion != "success" {
					t.Fatalf("after the verify pass once the connection was back the record of #%d is %+v, want ci-ok's success", at.number, state)
				}
			}
		})
	}
}

func TestAWholeReadThroughAForkThatMeetsItsConnectionDownKeepsItsRequestAndCountsNoFailedRead(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	pull := fakePull{number: 22418, sha: fmt.Sprintf("%040x", 22418)}
	for _, cut := range connectionCuts {
		t.Run(cut.name, func(t *testing.T) {
			t.Parallel()
			l := newHeadLockCut(t)
			h := l.h
			leases, probe := l.leases(t)
			h.startListener()
			reads := &readRecorder{}
			h.reconciler.GitHubReads = reads.record
			h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
			h.seedHead(parent, pull.number, pull.sha, "open", longAgo)
			h.exec(`update pull_request_heads set read_via = $3 where repo = $1 and number = $2`, parent, pull.number, gitHubRepository)
			h.github.setCheckRuns(gitHubRepository, pull.sha, actionsRun(pull, 1, "ci-ok"))
			h.github.setWorkflowRuns(gitHubRepository, pull.sha, ciRun())
			if err := delivery.RequestCIWholeReads(h.ctx, h.pool, []delivery.CIWholeRead{{Repo: parent, Number: int(pull.number), SHA: pull.sha}}); err != nil {
				t.Fatalf("ask a whole read of %s#%d: %v", parent, pull.number, err)
			}
			given := h.ciRow(parent, pull.number)
			asked := func() bool {
				t.Helper()
				return h.wholeReadAskedOf(parent, pull) == pull.sha
			}
			l.arm(cut, pull)
			passed := make(chan struct{})
			go func() {
				defer close(passed)
				duty.Exclusive(h.ctx, nil, leases, Lease, time.Time{}, 0, h.reconciler.Pass)
			}()

			l.cut(t)
			l.endedInTheOutage(t, passed, probe, Lease)
			if got := reads.take(); len(got) != 1 || got[0].read != githubreads.CIReconcile || !got[0].succeeded {
				t.Fatalf("the pass whose write met its connection down recorded the GitHub reads %+v, want one that succeeded", got)
			}
			if len(h.reconciler.headWaits) != 0 || !asked() {
				t.Fatalf("the pass whose write met its connection down left the waits %+v and the request standing %t, want no wait and the request", h.reconciler.headWaits, asked())
			}
			h.settleEndsTheRequest(parent, pull)
			if !asked() {
				t.Fatal("a settle ended the request of a read through a fork whose writes had not landed, and no pass takes the row up without it")
			}

			l.restore(t)
			h.reconciler.Pass(h.ctx)
			state := h.stateAt(gitHubRepository, pull.number, pull.sha)
			if state == nil || state.Checks["ci-ok"].Conclusion != "success" || !state.SuiteFacts["900"].Known() || asked() {
				t.Fatalf("after the pass once the connection was back the fork's record is %+v and the request stands %t, want the record written and the request cleared", state, asked())
			}
			if row := h.ciRow(parent, pull.number); row.passed || row.gaveUp != given.gaveUp {
				t.Fatalf("after the pass once the connection was back the parent's row is %+v, want no deadline passed and the give-up %q as it was", row, given.gaveUp)
			}
		})
	}
}

func TestAVerifyAnswerWhoseRecordWriteLostItsConnectionEndsThePassAndFreesItsLease(t *testing.T) {
	t.Parallel()
	pull := head(52)
	asked := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: "52", SHA: pull.sha}
	for _, row := range []struct {
		at, subject string
		seen        map[string][]string
	}{
		{at: checkRunsWrite, subject: recordReadOf(pull)},
		{at: answerWrite, subject: "$JS.API.STREAM.INFO.KV_" + bus.CIStateBucket, seen: map[string][]string{"900": {"1", "2"}}},
	} {
		t.Run(row.at, func(t *testing.T) {
			t.Parallel()
			l := newHeadLockCut(t)
			h := l.h
			leases, probe := l.leases(t)
			h.reconciler.VerifyLeases = leases
			h.startListener()
			h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
			h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
			h.issueInRepository(gitHubRepository, pull.number)
			lint := runAt(pull, 1, "lint", "completed", "success", "2026-11-05T02:50:00Z")
			h.github.setCheckRuns(gitHubRepository, pull.sha, lint, runAt(pull, 2, "test", "completed", "success", "2026-11-05T02:51:00Z"))
			open := atHead(gitHubRepository, pull.sha, checkSuite(900, "in_progress", "", githubActionsApp, "2026-11-05T02:51:00Z"))
			open["app"], open["latest_check_runs_count"] = object{"id": githubActionsApp, "slug": githubActionsSlug}, 2
			h.github.setCheckSuites(gitHubRepository, pull.sha, open)
			h.post("check_run", webhookFor("check_run", lint, pull.number), "d1")
			request := h.requestVerify(asked)
			l.armAt(row.at, connectionCuts[1], pull, row.subject)
			verified := make(chan struct{})
			go func() {
				defer close(verified)
				h.reconciler.Verify(h.ctx)
			}()

			l.cut(t)
			l.endedInTheOutage(t, verified, probe, VerifyLease)
			failed := h.reconciler.verifyFailed[verifyHeadKey(asked)]
			if failed.failures != 0 || h.logged("ci verify did not answer a verify request") {
				t.Fatalf("the verify pass counted the write that met its connection down as %d failed answers", failed.failures)
			}
			if !maps.EqualFunc(failed.suiteRuns, row.seen, slices.Equal[[]string]) {
				t.Fatalf("the verify pass remembers the open suites' runs %v, want %v for the next read to compare its own with", failed.suiteRuns, row.seen)
			}
			l.writeHeadInTheOutage(t, pull, "", pull.sha)
			l.restore(t)
			h.reconciler.Verify(h.ctx)

			state := h.stateAt(gitHubRepository, pull.number, pull.sha)
			if state == nil || state.Checks["test"].Conclusion != "success" || state.VerifiedRev < request.Revision {
				t.Fatalf("the head's record is %+v, want the missed test and the answer at revision %d, written by the verify pass after the connection was back", state, request.Revision)
			}
		})
	}
}

func TestAVerifyAnswerWhoseSuiteWriteWasLostIsWrittenWholeByTheNextPass(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	pull := head(57)
	asked := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: "57", SHA: pull.sha}
	for _, row := range []struct {
		name, repository string
		via, refused     bool
	}{
		{name: "a head of its own repository", repository: gitHubRepository},
		{name: "a head of its own repository that a pass gave up", repository: gitHubRepository, refused: true},
		{name: "a head whose row is read through a fork", repository: parent, via: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			l := newHeadLockCut(t)
			h := l.h
			h.startListener()
			h.besideAListenerThatMarksRecords()
			h.seedHead(row.repository, pull.number, pull.sha, "open", longAgo)
			if row.via {
				h.exec(`update pull_request_heads set read_via = $3 where repo = $1 and number = $2`, row.repository, pull.number, gitHubRepository)
			}
			lint := runAt(pull, 2, "lint", "completed", "success", "2026-11-05T02:50:00Z")
			if row.refused {
				h.github.answerStatus(runsOf(pull), http.StatusNotFound)
				h.pass()
				h.github.answerStatus(runsOf(pull), 0)
			}
			h.post("check_run", webhookFor("check_run", lint, pull.number), "d1")
			h.pass()
			if before := h.ciRow(row.repository, pull.number); before.read != pull.sha || (before.gaveUp == pull.sha) != (row.refused || row.via) {
				t.Fatalf("the pass before the verify request left the row %+v, want it stamped at the head, so no pass takes it up by itself, and given up %t", before, row.refused || row.via)
			}
			h.answersTwoSuites(pull)
			h.github.setCheckRuns(gitHubRepository, pull.sha, lint, actionsRun(pull, 1, "ci-ok"))
			h.requestVerify(asked)
			l.armAt(suiteWrite, connectionCuts[1], pull, recordReadOf(pull))
			verified := make(chan struct{})
			go func() {
				defer close(verified)
				h.reconciler.Verify(h.ctx)
			}()

			l.cut(t)
			testwait.Receive(t, "the verify pass whose suite write met its connection down to end", verified)
			l.restore(t)
			if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || len(state.Checks) != 2 || len(state.Suites) != 0 {
				t.Fatalf("after the lost suite write the head's record is %+v, want the run that was new to it and no suite", state)
			}
			if err := h.ciBucket().Delete(verifyRequestKey(asked)); err != nil {
				t.Fatalf("delete the verify request as the listener deletes that of an episode a new run ended: %v", err)
			}

			h.reconciler.Pass(h.ctx)
			if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || len(state.Suites) != 2 {
				t.Fatalf("after the next pass the head's record is %+v, want both suites that GitHub lists", state)
			}
			if request := h.wholeReadAskedOf(row.repository, pull); request != "" {
				t.Fatalf("after the pass that wrote the head whole a whole read is asked of %q, want none", request)
			}
			if after := h.ciRow(row.repository, pull.number); (after.gaveUp == pull.sha) != row.via {
				t.Fatalf("after the pass that wrote the head whole its row is %+v, want it given up %t: only a row read through a fork keeps its give-up", after, row.via)
			}
		})
	}
}
