//go:build !testhooks

package docs

import (
	"context"
	"log/slog"
	"time"

	"github.com/reearth/ygo/crdt"
)

// testHooks is empty: the production build holds no test hooks' state, so s.hooks is nil and
// every seam below does nothing. The testhooks build's twin is the state the hooks read and steer
// (testhooks_rooms.go).
type testHooks struct{}

// newTestHooks answers nil: the production build has no test hooks.
func newTestHooks(TestHooks) *testHooks { return nil }

// countRoomFailure does nothing.
func (*testHooks) countRoomFailure(string) {}

// countLockWaitingCompaction does nothing.
func (*testHooks) countLockWaitingCompaction(string) {}

// countRoomClose does nothing.
func (*testHooks) countRoomClose(string) {}

// recordCaughtUpHead does nothing.
func (*testHooks) recordCaughtUpHead(*Service, string, catchUpCause, *crdt.Doc) {}

// carryCatchUpCause does nothing.
func (*testHooks) carryCatchUpCause(string, catchUpCause) {}

// takeCatchUpCauses answers catchUpAsked, the empty set: nothing is carried.
func (*testHooks) takeCatchUpCauses(string) catchUpCause { return catchUpAsked }

// keepForLoadingRoom does nothing.
func (*testHooks) keepForLoadingRoom(*Service, string, catchUpCause) {}

// takeKeptForLoad answers catchUpAsked, the empty set: nothing is kept.
func (*testHooks) takeKeptForLoad(*Service, string) catchUpCause { return catchUpAsked }

// countListenStand does nothing.
func (*testHooks) countListenStand() {}

// countNotifiedIssueClose does nothing.
func (*testHooks) countNotifiedIssueClose(string) {}

// countRecheckedIssueClose does nothing.
func (*testHooks) countRecheckedIssueClose(string) {}

// countAwarenessChange does nothing.
func (*testHooks) countAwarenessChange(string, uint64, awarenessChange) {}

// countSettlementResumption does nothing.
func (*testHooks) countSettlementResumption([]string, time.Time) {}

// awaitPersistenceHold does nothing: no append waits.
func (*testHooks) awaitPersistenceHold(context.Context, string) {}

// parkAfterFirstAppend does nothing: no live write parks.
func (*testHooks) parkAfterFirstAppend(*slog.Logger, string) {}

// parkAfterCommit does nothing: no live write parks.
func (*testHooks) parkAfterCommit(*slog.Logger, string) {}
