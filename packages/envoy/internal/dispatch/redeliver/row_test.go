package redeliver

import (
	"testing"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/topology"
)

const redeliveryStream = "KV_" + envoybustest.WebhookRedeliveryBucket

func redeliveryRow(t *testing.T) []topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == redeliveryStream {
			return []topology.Store{store}
		}
	}
	t.Fatalf("topology.Declared() holds no row of %s", redeliveryStream)
	return nil
}

// The redelivery row's age is the sweep's retention, GitHub's horizon, so the bucket the topology
// Job makes forgets an attempt when the sweep stops looking for it.
func TestTheRedeliveryRowKeepsTheSweepsRetention(t *testing.T) {
	t.Parallel()
	row := redeliveryRow(t)[0]
	if row.Bucket == nil {
		t.Fatalf("the row of %s is no bucket row", redeliveryStream)
	}
	if row.Bucket.TTL != retention {
		t.Fatalf("the row of %s has the age %s, want the sweep's retention, %s", redeliveryStream, row.Bucket.TTL, retention)
	}
}
