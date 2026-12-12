//go:build !testhooks

package docs

import (
	"testing"
	"unsafe"
)

// closedSettlementTestHooks is the fixture's test hooks (newClosedSettlementFixtureTo): the
// production build has none to turn on.
var closedSettlementTestHooks = TestHooks{}

// roomFailures answers that no count was read: the production build counts no room failure
// (RoomCounters is the testhooks build's).
func (closedSettlementFixture) roomFailures() (int64, bool) { return 0, false }

func TestTheProductionServiceCarriesNoCommitHookState(t *testing.T) {
	t.Parallel()
	if size := unsafe.Sizeof(Service{}.commitHooks); size != 0 {
		t.Fatalf("the production document service carries %d bytes of test-only commit hook state; want zero", size)
	}
}
