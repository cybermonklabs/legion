package topology_test

import (
	"testing"

	"github.com/sjawhar/envoy/topology"
)

// TestTheKeptNoticesRowIsSizedForTheListenersCap pins the listeners' cap of given-up notices at the
// agreed 2,000 an hour and reads the limits the ENVOY_KEPT_NOTICES row declares. They must be the
// ones that cap sizes: 2 × 10 × (396 expiry notices + 3 listeners × 2,000 an hour × 73 hours) =
// 8,767,920 messages, of at most 798 bytes each, 6,996,800,160 bytes. The row derives its limits
// from the listeners' cap, so a change of the cap moves them and fails here, as it fails the
// listener's cap test, until the new cap and its limits are agreed.
func TestTheKeptNoticesRowIsSizedForTheListenersCap(t *testing.T) {
	t.Parallel()
	if topology.KeptGivenUpPerHour != 2_000 {
		t.Errorf("a listener stores at most %d given-up notices an hour, want the agreed 2,000", topology.KeptGivenUpPerHour)
	}
	for _, row := range topology.Declared() {
		if row.Name() != topology.KeptNoticesStream {
			continue
		}
		if config := row.Config(); config.MaxMsgs != 8_767_920 || config.MaxBytes != 6_996_800_160 {
			t.Fatalf("%s holds at most %d messages and %d bytes, want 8,767,920 and 6,996,800,160, the limits 2,000 given-up notices an hour size", topology.KeptNoticesStream, config.MaxMsgs, config.MaxBytes)
		}
		return
	}
	t.Fatalf("no declared row is %s", topology.KeptNoticesStream)
}
