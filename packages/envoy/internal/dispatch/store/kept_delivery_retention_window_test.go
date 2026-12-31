package store

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/roleholder"
)

func TestTheKeptDeliveryRetentionsHourIsTheKeepWindow(t *testing.T) {
	t.Parallel()
	if hour := KeptDeliveryExpiryRetention - contracts.DeliveryDuplicateWindow; hour != roleholder.KeptRoleWindow {
		t.Errorf("KeptDeliveryExpiryRetention less contracts.DeliveryDuplicateWindow = %s, want the keep window, roleholder.KeptRoleWindow, %s",
			hour, roleholder.KeptRoleWindow)
	}
}
