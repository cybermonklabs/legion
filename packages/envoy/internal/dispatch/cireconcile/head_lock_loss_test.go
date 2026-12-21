package cireconcile

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// connectionCut is how a row of the head lock's tests cuts the connection of the writes made under
// the lock: refused cuts it in the headLocked hook, before the write, so the write's first call
// finds it down and nats.go refuses it unsent; otherwise the hook withholds the reply of that
// first call, the record's read, and the row cuts the connection while the read waits for it, so
// the cut loses it. Either way the cut refuses every reconnect until the row restores it.
type connectionCut struct {
	name    string
	refused bool
}

var connectionCuts = []connectionCut{
	{name: "a write refused while its connection is down", refused: true},
	{name: "a write whose reply the cut lost"},
}

// headLockCut is a harness on a reply hold (testnats.ReplyHold) whose client reconnects within
// 10 ms of a restore, and the cut of a row of the head lock's tests, which the first lock of
// pull's head arms (arm) and the row then makes (cut).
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
	h := newHarnessOn(t, verdictAppID, hold.URL(), bus.WithReconnectWait(10*time.Millisecond))
	return &headLockCut{h: h, hold: hold, locked: make(chan *testnats.HeldReplies, 1), proceed: make(chan struct{})}
}

// arm makes the first lock of pull's head the place of cut: there it holds the reply of the read
// of the record of pull the writes under the lock make, and for a refused cut it waits until the
// row has cut the connection.
func (l *headLockCut) arm(cut connectionCut, pull fakePull) {
	read := "$JS.API.DIRECT.GET.KV_" + bus.CIStateBucket + ".$KV." + bus.CIStateBucket + "." +
		cistore.Key(gitHubOwner, gitHubName, strconv.FormatInt(pull.number, 10), pull.sha)
	armed := false
	l.h.reconciler.hooks = &passHooks{headLocked: func(_ string, _ int, sha string) {
		if sha != pull.sha || armed {
			return
		}
		armed = true
		if cut.refused {
			l.locked <- nil
			<-l.proceed
			return
		}
		l.locked <- l.hold.Hold(read)
	}}
}

// cut waits for the lock arm armed, cuts the connection as cut says, and waits until nats.go
// reads it down.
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

// leases is the lease pool's caller the row's pass takes its lease with, and another, the second
// taker's, which probes the same lease from a connection of its own.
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

// endedInTheOutage fails the row unless passed, the pass the row cut the connection of, ends while
// the connection is still down, and another taker then takes the pass's lease, lease, while it is
// still down.
func (l *headLockCut) endedInTheOutage(t *testing.T, passed <-chan struct{}, probe duty.Leases, lease string) {
	t.Helper()
	// A minute from the cut rather than the test binary's give-up, which every row shares: a pass
	// that does not end would otherwise hold its row to that give-up, and a row that -parallel
	// started after it would meet the give-up in its set-up rather than here.
	testwait.Eventually(t, "the pass whose write met its connection down to end while the connection is down", func() bool {
		select {
		case <-passed:
			return true
		default:
			return false
		}
	})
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

// writeHeadInTheOutage writes pull's head from before to after while the connection is down, and
// fails the row unless the write commits inside the outage.
func (l *headLockCut) writeHeadInTheOutage(t *testing.T, pull fakePull, before, after string) {
	t.Helper()
	if err := l.h.pushTo(gitHubRepository, pull.number, before, after); err != nil {
		t.Fatalf("the write of #%d's head while the connection was down: %v", pull.number, err)
	}
	if l.h.bus.Connection().IsConnected() {
		t.Fatal("the connection was back before the head's write committed; the row needs that commit inside the outage")
	}
}

// restore restores the connection and waits until nats.go reads it up.
func (l *headLockCut) restore(t *testing.T) {
	t.Helper()
	l.hold.Restore()
	conn := l.h.bus.Connection()
	testwait.Until(t, "nats.go to read the connection up once the cut was restored", func() (string, bool) {
		return conn.Status().String(), conn.IsConnected()
	})
}

// A pass under its lease whose record write under the lock of the pull request's head met its
// connection down answers the loss and ends, which frees its lease (writeUnderHeadLock): the pass
// ends while the connection is still down, with no failure counted against the head, another taker
// then takes the lease, and a write of the pull request's head commits, all inside the outage. Once
// the connection is back the next pass reads the head again: it writes nothing when the head moved,
// and writes the record when the head stayed. The head's write in the outage gives the head a fresh
// event, which a pass takes up only once it is UnreadGrace old (unreadHeadsQuery), so where the
// head stayed the row moves that event back past the grace before the next pass rather than wait it
// out. The write meets the connection down in two ways (connectionCuts): nats.go refuses it unsent,
// or the cut loses its reply.
//
// The control is the code of c88e5ff8, where the pass let the head's lock go and waited for the
// connection inside its lease (Writer.Reconnected): the pass does not end inside the outage, and
// the row gives up at its wait for that end. A takeUpHead that takes the loss
// (errWriteMetConnectionDown) for a write that failed fails it too, at the failure it counts.
func TestARecordWriteThatMeetsItsConnectionDownEndsThePassAndFreesItsLease(t *testing.T) {
	t.Parallel()
	pull := head(46)
	for _, cut := range connectionCuts {
		t.Run(cut.name, func(t *testing.T) {
			t.Parallel()
			for _, row := range []struct {
				name string
				// before and after are the head write's: its former head, "" for none, and its
				// head.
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
					h.listHeads(pull)
					h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
					l.arm(cut, pull)
					passed := make(chan struct{})
					go func() {
						defer close(passed)
						duty.Exclusive(h.ctx, nil, leases, Lease, time.Time{}, 0, h.reconciler.Pass)
					}()

					l.cut(t)
					l.endedInTheOutage(t, passed, probe, Lease)
					for key, wait := range h.reconciler.headWaits {
						if wait.failures != 0 {
							t.Fatalf("the pass counted the write that met its connection down as %d failed reads of %v", wait.failures, key)
						}
					}
					l.writeHeadInTheOutage(t, pull, row.before, row.after)
					l.restore(t)
					if !row.moved {
						if _, err := h.pool.Exec(h.ctx, `update pull_request_heads set event_at = $3 where repo = $1 and number = $2`,
							gitHubRepository, pull.number, longAgo); err != nil {
							t.Fatalf("move the event of #%d's head back past the grace: %v", pull.number, err)
						}
					}
					h.reconciler.Pass(h.ctx)

					state := h.stateAt(gitHubRepository, pull.number, pull.sha)
					if row.moved {
						h.requireFormerHead(gitHubRepository, pull.number, pull.sha)
						if state != nil {
							t.Fatalf("a pass wrote a record of the head its pull request left during the outage: %+v", state)
						}
						return
					}
					if state == nil || state.Checks["ci-ok"].Conclusion != "success" {
						t.Fatalf("the head's record is %+v, want ci-ok's success written by the pass after the connection was back", state)
					}
				})
			}
		})
	}
}

// The verify loop's answer to a verify request, written under the lock of the pull request's head
// (readRequested) under the loop's lease, whose record write lost its connection, answers the loss
// and ends the pass, as the reconcile pass does: the pass ends while the connection is still down,
// with no failure counted against the request's head, another taker then takes the ci-verify
// lease, and a write of the pull request's head at the same commit commits, all inside the outage.
// Once the connection is back the next verify pass finds the request still there and writes both
// what GitHub answered and the answer (MarkVerified).
//
// The control is the code of c88e5ff8, where the verify pass waited for the connection inside its
// lease (Writer.Reconnected): the pass does not end inside the outage, and the row gives up at its
// wait for that end. A readRequested that takes the loss (errWriteMetConnectionDown) for a write
// that failed fails it too, at the failed answer it counts.
func TestAVerifyAnswerWhoseRecordWriteLostItsConnectionEndsThePassAndFreesItsLease(t *testing.T) {
	t.Parallel()
	pull := head(52)
	asked := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: "52", SHA: pull.sha}
	l := newHeadLockCut(t)
	h := l.h
	leases, probe := l.leases(t)
	h.reconciler.VerifyLeases = leases
	h.startListener()
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
	h.issueInRepository(gitHubRepository, pull.number)
	lint := runAt(pull, 1, "lint", "completed", "success", "2026-11-05T03:01:00Z")
	h.github.setCheckRuns(gitHubRepository, pull.sha, lint, runAt(pull, 2, "test", "completed", "success", "2026-11-05T03:02:00Z"))
	h.post("check_run", webhookFor("check_run", lint, pull.number), "d1")
	request := h.requestVerify(asked)
	l.arm(connectionCut{name: "a write whose reply the cut lost"}, pull)
	verified := make(chan struct{})
	go func() {
		defer close(verified)
		h.reconciler.Verify(h.ctx)
	}()

	l.cut(t)
	l.endedInTheOutage(t, verified, probe, VerifyLease)
	if failed := h.reconciler.verifyFailed[verifyHeadKey(asked)]; failed.failures != 0 || h.logged("ci verify did not answer a verify request") {
		t.Fatalf("the verify pass counted the write that met its connection down as %d failed answers", failed.failures)
	}
	l.writeHeadInTheOutage(t, pull, "", pull.sha)
	l.restore(t)
	h.reconciler.Verify(h.ctx)

	state := h.stateAt(gitHubRepository, pull.number, pull.sha)
	if state == nil || state.Checks["test"].Conclusion != "success" || state.VerifiedRev < request.Revision {
		t.Fatalf("the head's record is %+v, want the missed test and the answer at revision %d, written by the verify pass after the connection was back", state, request.Revision)
	}
}
