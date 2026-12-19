package delivery

import (
	"fmt"
	"testing"
)

// TestZZStaleHandBackRepro runs copies of the two unconfirmed hand-back rows side by side (scratch,
// not for merge).
func TestZZStaleHandBackRepro(t *testing.T) {
	t.Parallel()
	for i := range 12 {
		t.Run(fmt.Sprintf("stale-%d", i), TestAHandBackOnAConnectionGivenUpAsStaleNeverReachesTheStandbysDurable)
		t.Run(fmt.Sprintf("shutdown-%d", i), TestAHandBackUnconfirmedInTheSocketAtShutdownNeverReachesTheStandbysDurable)
	}
}
