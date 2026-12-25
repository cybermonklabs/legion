//go:build natslive

package nativeaccounts_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/nativeaccounts"
)

// Scratch only: a layout whose listener entry names no listener machine id renders nothing.
func TestScratchListenerEntryOfNoMachineIDIsRefused(t *testing.T) {
	for _, id := range []string{"", "has space", "a.b*"} {
		l := layout(t, nativeaccounts.FanoutAccount)
		l.Listeners = []nativeaccounts.ListenerEntry{{MachineID: id}}
		accounts, err := nativeaccounts.Accounts(l)
		t.Logf("machine id %q: %d bytes, %v", id, len(accounts), err)
		if err == nil {
			t.Errorf("machine id %q rendered a layout", id)
		}
	}
}
