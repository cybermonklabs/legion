// Package cleanupwait bounds cleanup waits for database fixtures.
package cleanupwait

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// HangGuardMargin is what a hang guard leaves before go test's alarm (the binary's deadline), for
// the failure it reports and the cleanups after it.
const HangGuardMargin = 5 * time.Second

// HangGuardAt is the moment a wait past the connect end (end, testdb.ConnectEnd) gives up: past
// that end the shared wait cannot serve, since it gives up there itself, so such a wait runs until
// the binary's deadline less HangGuardMargin. Only a call that never returns reaches it: a guard
// against a hang, never a bound a row proves.
func HangGuardAt(end time.Time) time.Time {
	return end.Add(testwait.Margin - HangGuardMargin)
}

// AwaitStopped waits, in a cleanup, for done, closed when a goroutine the test started has
// returned once its context ended. A cleanup that starts at or past the connect end waits until
// HangGuardAt, since past that end the shared wait asks once and fails. Only a goroutine that
// never returns reaches the guard, which names the failure by what.
func AwaitStopped(t testing.TB, what string, done <-chan struct{}) {
	t.Helper()
	end, bounded := testdb.ConnectEnd(t)
	if !bounded || time.Now().Before(end) {
		testwait.Receive(t, what, done)
		return
	}
	guard := time.NewTimer(time.Until(HangGuardAt(end)))
	defer guard.Stop()
	select {
	case <-done:
	case <-guard.C:
		t.Fatalf("storetest: waiting for %s, it had not happened at the hang guard, %s past the connect end", what, testwait.Margin-HangGuardMargin)
	}
}
