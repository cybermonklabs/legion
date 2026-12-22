package main

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The forcing of control 1755-restart-mark, which only a test overlay adds. It holds the first
// successful restart of forced1755Session's relay directly after that restart released the
// session's lock (relayRestartUnlockedHook), and releases it only once apply has decided a restart
// notice whose heard is past the held restart's mark (relayAppliedHook): the later-mark notice
// rebuildFilter sends while it holds the lock. No other notice releases it. rebuildFilter waits for
// the hold before it takes the lock (awaitHeld1755), so its mark is always taken after the held
// restart's. A restart that records its mark only after its unlock has not recorded it during the
// hold, so apply reads no restart and only wakes the run, the held restart's pull drops that wake,
// and rebuildFilter's wait for two users of the lock gives up at its named bound. A restart that
// records its mark before its unlock has apply restart the run.
const forced1755Session = "ses_lost_lane_never_claimed"

var (
	// err is nil only for a restart that succeeded: its consumer call and its settle both.
	relayRestartUnlockedHook func(sessionID string, at uint64, err error)
	relayAppliedHook         func(sessionID string, notice relayNotice)

	forced1755Held    = make(chan struct{})
	forced1755Release = make(chan struct{})
	forced1755HeldAt  atomic.Uint64
	forced1755Hold    sync.Once
	forced1755Free    sync.Once
)

func init() {
	relayRestartUnlockedHook = func(sessionID string, at uint64, err error) {
		if sessionID != forced1755Session || err != nil {
			return
		}
		first := false
		forced1755Hold.Do(func() { first = true })
		if !first {
			return
		}
		forced1755HeldAt.Store(at)
		fmt.Println("FORCED 1755-restart-mark")
		close(forced1755Held)
		<-forced1755Release
	}
	relayAppliedHook = func(sessionID string, notice relayNotice) {
		if sessionID != forced1755Session || notice.event&relayRestart == 0 {
			return
		}
		select {
		case <-forced1755Held:
		default:
			return
		}
		if notice.heard <= forced1755HeldAt.Load() {
			return
		}
		forced1755Free.Do(func() { close(forced1755Release) })
	}
}

// awaitHeld1755 waits, for forced1755Session alone, until its relay's first successful restart is
// held after its unlock.
func awaitHeld1755(t *testing.T, sessionID string) {
	t.Helper()
	if sessionID != forced1755Session {
		return
	}
	testwait.Receive(t, "the forced hold of "+sessionID+"'s first restart after its unlock", (<-chan struct{})(forced1755Held))
}
