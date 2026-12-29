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

const documentSocketTestWait = 10 * time.Second

func awaitDocumentSocketHeartbeat(t *testing.T, fake *clocktest.Fake, what string, at time.Time) {
	t.Helper()
	testwait.WithinPolling(t, documentSocketTestWait, testwait.Poll, what+" armed for "+at.Format(time.RFC3339Nano), func() bool {
		return slices.ContainsFunc(fake.Armed(), at.Equal)
	})
}

func driveHeartbeats(t *testing.T, fake *clocktest.Fake, first time.Time, n int, every time.Duration, sockets int) time.Time {
	t.Helper()
	at := first
	for range n {
		awaitArmedCountAt(t, fake, "the sockets' check", at, sockets)
		fake.Set(at)
		at = at.Add(every)
	}
	awaitArmedCountAt(t, fake, "the sockets' check after the ones the row moved through", at, sockets)
	return at
}

func checkedThrough(t *testing.T, served *server, fake *clocktest.Fake, first time.Time, n int, every time.Duration, sockets int) time.Time {
	t.Helper()
	at := first
	for range n {
		checked := served.heartbeatChecks.Load()
		moved := at
		awaitArmedCountAt(t, fake, "the sockets' check", at, sockets)
		fake.Set(at)
		at = at.Add(every)
		awaitArmedAt(t, fake, "a socket's check after the one the row moved to", at)
		checksReturn(t, served, fmt.Sprintf("the %d sockets' checks at %s, and the project reads they started, to return", sockets, moved.Format(time.RFC3339Nano)), checked, sockets, nil)
	}
	return at
}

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

func checksReturnAlone(t *testing.T, served *server, what string, checked int64, n int) {
	t.Helper()
	waitUntil(t, what, func() bool {
		return served.heartbeatChecks.Load() >= checked+int64(n)
	})
}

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
