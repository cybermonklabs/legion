package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/roleholder"
)

// Dispatch keeps the record of a kept delivery's end (kept_delivery_expiries) for
// KeptDeliveryExpiryRetention: the copy's hour on the role's kept lane, plus a margin of 72 hours
// for a Dispatch outage, set equal to contracts.DeliveryDuplicateWindow. The copy's hour is the
// listener's keep window, which it reads from roleholder.KeptRoleWindow (roleKeepWindow,
// cmd/listener/role_keep.go), so a change to the keep window that leaves the retention fails here.
func TestTheKeptDeliveryRetentionsHourIsTheKeepWindow(t *testing.T) {
	t.Parallel()
	if hour := KeptDeliveryExpiryRetention - contracts.DeliveryDuplicateWindow; hour != roleholder.KeptRoleWindow {
		t.Errorf("KeptDeliveryExpiryRetention less contracts.DeliveryDuplicateWindow = %s, want the keep window, roleholder.KeptRoleWindow, %s",
			hour, roleholder.KeptRoleWindow)
	}
}
