package cireconcile

import (
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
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

// writeHeadInTheOutage writes pull's head from before to after while the connection is down, and
// fails the row unless the write commits inside the outage while ran, the pass or verify pass the
// row cut the connection of, still runs.
func (l *headLockCut) writeHeadInTheOutage(t *testing.T, pull fakePull, before, after string, ran <-chan struct{}) {
	t.Helper()
	wrote := make(chan error, 1)
	go func() { wrote <- l.h.pushTo(gitHubRepository, pull.number, before, after) }()
	if err := testwait.Receive(t, "a write of the pull request's head to commit while the connection is down", wrote); err != nil {
		t.Fatalf("the write of #%d's head while the connection was down: %v", pull.number, err)
	}
	if l.h.bus.Connection().IsConnected() {
		t.Fatal("the connection was back before the head's write committed; the row needs that commit inside the outage")
	}
	select {
	case <-ran:
		t.Fatal("the pass the row cut the connection of ended inside the outage, want it waiting for the connection to write again")
	default:
	}
}

// A pass whose record write under the lock of the pull request's head met its connection down lets
// that lock go while it waits for the connection (writeUnderHeadLock): a write of the pull
// request's head, which needs no NATS, commits while the connection is still down. Once the
// connection is back the pass takes the lock again and checks the head again: it writes nothing
// when the head moved, and writes the record when the head stayed. The write meets the connection
// down in two ways (connectionCuts): nats.go refuses it unsent, or the cut loses its reply; the
// row restores the connection only once the head's write has committed.
//
// The control is the pass as it was before it let the lock go: its record write waits for the
// connection, or backs off into the outage, under the lock, the head's write queues behind the lock
// and does not commit before the restore, and the row gives up at its wait for the commit.
func TestARecordWriteThatMeetsItsConnectionDownLetsGoOfTheHeadsLock(t *testing.T) {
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
					h.startListener()
					h.besideAListenerThatMarksRecords()
					h.listHeads(pull)
					h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
					l.arm(cut, pull)
					passed := make(chan struct{})
					go func() {
						defer close(passed)
						h.reconciler.Pass(h.ctx)
					}()

					l.cut(t)
					l.writeHeadInTheOutage(t, pull, row.before, row.after, passed)
					l.hold.Restore()
					testwait.Receive(t, "the pass to end once the connection was back", passed)

					state := h.stateAt(gitHubRepository, pull.number, pull.sha)
					if row.moved {
						h.requireFormerHead(gitHubRepository, pull.number, pull.sha)
						if state != nil {
							t.Fatalf("the pass wrote a record of the head its pull request left during the outage: %+v", state)
						}
						if !h.logged("ci reconcile wrote nothing of a head it read: its pull request moved on while GitHub answered") {
							t.Fatalf("the pass did not say it wrote nothing of the moved head:\n%s", h.logs.String())
						}
						return
					}
					if state == nil || state.Checks["ci-ok"].Conclusion != "success" {
						t.Fatalf("the head's record is %+v, want ci-ok's success written once the connection was back", state)
					}
				})
			}
		})
	}
}

// The verify loop's answer to a verify request, written under the lock of the pull request's head
// (readRequested), lets that lock go while its record write waits for the connection the cut lost,
// as the pass does: a write of the pull request's head at the same commit commits while the
// connection is still down. Once the connection is back the loop takes the lock again, finds the
// head as it stood, and writes both what GitHub answered and the answer (MarkVerified).
//
// The control is the verify loop as it was before it let the lock go: its record write waits for
// the connection under the lock, the head's write does not commit before the restore, and the row
// gives up at its wait for the commit.
func TestAVerifyAnswerWhoseRecordWriteLostItsConnectionLetsGoOfTheHeadsLock(t *testing.T) {
	t.Parallel()
	pull := head(52)
	asked := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: "52", SHA: pull.sha}
	l := newHeadLockCut(t)
	h := l.h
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
	l.writeHeadInTheOutage(t, pull, "", pull.sha, verified)
	l.hold.Restore()
	testwait.Receive(t, "the verify pass to end once the connection was back", verified)

	state := h.stateAt(gitHubRepository, pull.number, pull.sha)
	if state == nil || state.Checks["test"].Conclusion != "success" || state.VerifiedRev < request.Revision {
		t.Fatalf("the head's record is %+v, want the missed test and the answer at revision %d, written once the connection was back", state, request.Revision)
	}
}
