//go:build testhooks

package store

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// TestAPassOverALiveRowTheLeaderCannotReadPurgesNothing: the scan's watch ends before the bucket's
// rows, and the leader lists the oldest live row and finds no message there. A scan that left the row
// out would put the purge's floor above it, and the purge deletes on every server.
func TestAPassOverALiveRowTheLeaderCannotReadPurgesNothing(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, kv := rawInterestBucket(t, conn)
	const markers = 2
	seedMarkers(t, kv, markers)
	seedLive(t, kv, 2)
	const oldest = "ses_live_000"

	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.InterestBucket)
	records, logger := ownJSONLogs(t)
	var watches *kvwatchtest.EarlyWatches
	collector := collectorOf(openRegistry(t, bustest.Fixture(testnats.Connect(t, unread.URL())), WithLogger(logger), WithBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
		watches = &kvwatchtest.EarlyWatches{KeyValue: kv.WatchHandle()}
		return bus.NewKeyValue(kv.Legacy(), watches, kv.Streams())
	})))
	watches.End(0)
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.InterestBucket, oldest), -1)
	if purged, err := collector.pass(js); err != nil || purged != 0 {
		t.Errorf("a pass over a live row the leader does not read purged %d messages (%v), want none", purged, err)
	}
	refused := jsonRecord(t, records(), "interest marker collection refused")
	if refused["level"] != "WARN" || refused["reason"] != "its scan of the bucket did not complete" {
		t.Errorf("the refusal's line = %v, want a WARN that its scan of the bucket did not complete", refused)
	}
	if _, err := kv.Get(oldest); err != nil {
		t.Errorf("the live row %s after the pass: %v", oldest, err)
	}

	unread.Heal()
	watches.End(0)
	if purged, err := collector.pass(js); err != nil || purged != markers {
		t.Errorf("a pass over rows the leader reads purged %d messages (%v), want the %d delete markers", purged, err, markers)
	}
}
