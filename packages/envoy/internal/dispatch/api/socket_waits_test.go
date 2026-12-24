// socket_waits_test.go holds the waits that move a fake server clock through the checks of the
// sockets a row has open and wait for those checks to return, which the socket rows of several
// files share.
package api

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// driveHeartbeats moves fake through n of the server's credential checks from first, each one
// check after the one before, waiting before each move for every one of the sockets open to have
// armed it there, and answers the check after them once one is armed. The server arms its next
// check before it resolves its caller again and receives that check only once the one before has
// returned, so each check seen armed proves every check two or more before it found the caller
// still resolving.
func driveHeartbeats(t *testing.T, fake *clocktest.Fake, first time.Time, n int, every time.Duration, sockets int) time.Time {
	t.Helper()
	at := first
	for range n {
		awaitArmedCountAt(t, fake, "the sockets' heartbeat", at, sockets)
		fake.Set(at)
		at = at.Add(every)
	}
	awaitArmedAt(t, fake, "the socket's heartbeat after the ones the row moved through", at)
	return at
}

// checkedThrough moves fake through n checks of the sockets open from first, every apart, one at a
// time as driveHeartbeats moves them, and answers the check after them. After each move it waits
// until every one of those sockets' checks there, and every project read started by then, has
// returned (checksReturn). driveHeartbeats returns once one socket has armed the check after, and
// a socket arms it before it checks the one before, so that check may still be running; a project
// read runs beside the checks and answers later still (whileCallerResolves). A row that moves on
// before they return has a check or a read read its next change a check early, has a
// broker-issued token's check that waits for the broker reach its deadline (brokerTokenStillLive)
// and close the sound socket for a reopen, or has a read due at the next check find the one before
// still in flight and start late, since one read runs at a time. The counts are read before each
// move, so the row calls it with no check running.
func checkedThrough(t *testing.T, served *server, fake *clocktest.Fake, first time.Time, n int, every time.Duration, sockets int) time.Time {
	t.Helper()
	at := first
	for range n {
		checked := served.heartbeatChecks.Load()
		moved := at
		at = driveHeartbeats(t, fake, at, 1, every, sockets)
		checksReturn(t, served, fmt.Sprintf("the %d sockets' checks at %s, and the project reads they started, to return", sockets, moved.Format(time.RFC3339Nano)), checked, sockets, nil)
	}
	return at
}

// checksReturn waits until the server's count of finished checks (server.heartbeatChecks) has
// passed checked by sockets and every project read started by then has answered
// (server.roomReadsAnswered against server.roomReadsStarted), or until ended, where not nil, says
// the row's socket has ended. A read due by a check's moment has started before that check is
// counted where no read was in flight then; one due while a read ran starts once that read answers,
// and the wait does not cover it. what names the wait.
func checksReturn(t *testing.T, served *server, what string, checked int64, sockets int, ended func() bool) {
	t.Helper()
	waitUntil(t, what, func() bool {
		if ended != nil && ended() {
			return true
		}
		answered := served.roomReadsAnswered.Load()
		return served.heartbeatChecks.Load() >= checked+int64(sockets) && answered >= served.roomReadsStarted.Load()
	})
}

// checksReturnAlone waits until the server's count of finished checks (server.heartbeatChecks) has
// passed checked by n, and, unlike checksReturn, for no project read: the row holds the project
// reads those checks started, which answer only once it lets them go, or its sockets read no
// project. what names the wait.
func checksReturnAlone(t *testing.T, served *server, what string, checked int64, n int) {
	t.Helper()
	waitUntil(t, what, func() bool {
		return served.heartbeatChecks.Load() >= checked+int64(n)
	})
}

// socketChecksResolve moves fake, the server's clock, through each check of the one socket open on
// served from first up to next, not including next, one at a time, and then waits for the check at
// next to be armed. At each check it waits for the socket to arm it, moves fake there, and waits
// until the check, and every project read started by then, has returned (checksReturn), and, where
// reads is not nil, until the check has read reads, the clock it reads first while the entry it
// resolves from stands: a check that skipped a beat, or one on a clock of its own, never makes the
// read. Each check has returned before the row moves on, so none reads a later moment than its
// own: a personal token's check reads the clock again once it has found its entry
// (identity.Cache.Reached), and that read made at next would be held there (socketClosesAtNext)
// and keep the check at next from starting.
//
// open says whether the socket is still open, nil where the row holds no socket, and the row fails
// as soon as it is not, naming the check not yet taken. The socket takes a check only once the one
// before has answered without closing it, so each check taken says the one before found the
// caller still resolving. Neither the arm of the check after nor a check's own count says it of
// that check, since a socket arms its next check before it asks the one due, and counts a check
// before a refusal closes it (whileCallerResolves): a row that needs a check's own answer passes
// next one check past the check after it.
func socketChecksResolve(t *testing.T, served *server, fake *clocktest.Fake, reads *verifierClock, first, next time.Time, check time.Duration, open func() bool, what string) {
	t.Helper()
	closed := func() bool { return open != nil && !open() }
	for at := first; ; at = at.Add(check) {
		armed := testwait.Until(t, what+": its check armed for "+at.Format(time.RFC3339Nano)+", or its end (the deadlines armed)", func() ([]time.Time, bool) {
			armed := fake.Armed()
			return armed, closed() || slices.ContainsFunc(armed, at.Equal)
		})
		if closed() {
			t.Fatalf("%s ended with its check at %s not yet taken (deadlines armed: %v), want it open: an earlier check refused its caller", what, at.Format(time.RFC3339Nano), armed)
		}
		if !at.Before(next) {
			return
		}
		checked := served.heartbeatChecks.Load()
		var before int64
		if reads != nil {
			before = reads.reads.Load()
		}
		fake.Set(at)
		checksReturn(t, served, fmt.Sprintf("%s: its check at %s, and the project reads it started, to return, or its end", what, at.Format(time.RFC3339Nano)), checked, 1, closed)
		if served.heartbeatChecks.Load() == checked {
			t.Fatalf("%s ended with its check at %s not yet taken, want it open: an earlier check refused its caller", what, at.Format(time.RFC3339Nano))
		}
		if reads != nil {
			waitUntil(t, fmt.Sprintf("%s: its check at %s to read its caller's entry, or its end", what, at.Format(time.RFC3339Nano)), func() bool {
				return closed() || reads.reads.Load() > before
			})
		}
	}
}
