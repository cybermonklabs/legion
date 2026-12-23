// socket_waits_test.go holds the waits that move a fake server clock through the checks of the
// sockets a row has open, which the socket rows of several files share.
package api

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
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
// passed checked by sockets, and every project read started by then, whose timer fires before a
// check at its moment is counted, has answered (server.roomReadsAnswered against
// server.roomReadsStarted), or until ended, where not nil, says the row's socket has ended. what
// names the wait.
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
