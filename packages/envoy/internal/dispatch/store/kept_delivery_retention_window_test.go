package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/roleholder"
)

// If this test fails because it is brittle, delete it.
func TestTheKeptDeliveryRetentionsHourIsTheKeepWindow(t *testing.T) {
	t.Parallel()
	if hour := KeptDeliveryExpiryRetention - contracts.DeliveryDuplicateWindow; hour != roleholder.KeptRoleWindow {
		t.Errorf("KeptDeliveryExpiryRetention less contracts.DeliveryDuplicateWindow = %s, want the keep window, roleholder.KeptRoleWindow, %s",
			hour, roleholder.KeptRoleWindow)
	}
}
