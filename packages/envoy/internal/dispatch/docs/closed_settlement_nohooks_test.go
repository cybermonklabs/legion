//go:build !testhooks

package docs

import (
	"testing"
	"unsafe"
)

var closedSettlementTestHooks = TestHooks{}

func (closedSettlementFixture) roomFailures() (int64, bool) { return 0, false }

func TestTheProductionServiceCarriesNoCommitHookState(t *testing.T) {
	t.Parallel()
	if size := unsafe.Sizeof(Service{}.commitHooks); size != 0 {
		t.Fatalf("the production document service carries %d bytes of test-only commit hook state; want zero", size)
	}
}
