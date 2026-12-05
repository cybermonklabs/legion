//go:build !testhooks

package docs

// closedSettlementTestHooks is the fixture's test hooks (newClosedSettlementFixtureTo): the
// production build has none to turn on.
var closedSettlementTestHooks = TestHooks{}

// roomFailures answers that no count was read: the production build counts no room failure
// (RoomCounters is the testhooks build's).
func (closedSettlementFixture) roomFailures() (int64, bool) { return 0, false }
