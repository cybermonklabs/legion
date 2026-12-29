package topology_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const presenceKey = "s1.i1"

// The presence row is a stream that a client opens as a bucket. Applied alone on an empty
// three-member hub, it makes KV_envoy_presence, which nats.go opens as the bucket envoy_presence:
// a put and a get of a presence key work, and a purge, which nats.go sends with a rollup header,
// is refused, the key kept. Over the bucket nats.go's CreateKeyValue made with the row's other
// settings and no byte limit, the apply refuses the limit alone, since no apply lowers one, turns
// rollup headers off, sets the table's stamps and the stream's identity, and keeps the key put
// before it.
func TestThePresenceRowOpensAsABucket(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, "KV_envoy_presence")

	t.Run("an apply on an empty hub", func(t *testing.T) {
		h := startHub(t)
		if changes := h.applied(t, []topology.Store{row}); !slices.Equal(changes, []reconcile.Change{{Stream: "KV_envoy_presence"}}) {
			t.Fatalf("the apply returned %v, want the presence stream made alone", changes)
		}
		kv, err := h.admin.KeyValue("envoy_presence")
		if err != nil {
			t.Fatalf("open the applied stream as the bucket envoy_presence: %v", err)
		}
		if _, err := kv.Put(presenceKey, []byte("present")); err != nil {
			t.Fatalf("put %s: %v", presenceKey, err)
		}
		requirePresent(t, kv)
		if err := kv.Purge(presenceKey); err == nil {
			t.Fatalf("a purge of %s, which carries a rollup header, was taken, want it refused", presenceKey)
		}
		requirePresent(t, kv)
	})

	t.Run("an apply over the bucket nats.go made", func(t *testing.T) {
		h := startHub(t)
		kv, err := h.admin.CreateKeyValue(&nats.KeyValueConfig{
			Bucket: "envoy_presence", History: 1, TTL: time.Hour, Storage: nats.FileStorage, Replicas: 3,
		})
		if err != nil {
			t.Fatalf("make the bucket envoy_presence as nats.go makes it: %v", err)
		}
		h.settle(t, []topology.Store{row})
		if _, err := kv.Put(presenceKey, []byte("present")); err != nil {
			t.Fatalf("put %s: %v", presenceKey, err)
		}
		changes, err := h.apply(t, []topology.Store{row})
		got := findingsOf(err)
		limit := []reconcile.Difference{{Stream: row.Name(), Field: "max_bytes", Declared: fmt.Sprint(row.Config().MaxBytes), Deployed: "-1"}}
		if !slices.Equal(got.refused, limit) || len(got.rooms)+len(got.missing)+len(got.other) > 0 {
			t.Fatalf("the apply over the bucket nats.go made returned %v, want its first byte limit refused alone", err)
		}
		want := []changeKey{{row.Name(), "", "allow_rollup_hdrs"}, {row.Name(), "", "metadata.envoy.topology.inputs"},
			{row.Name(), "", "metadata.envoy.topology.version"}, {row.Name(), "", "metadata." + topology.StreamIDMetadataKey}}
		if keys := changeKeys(changes); !slices.Equal(keys, want) {
			t.Fatalf("the apply over the bucket nats.go made returned %v, want the rollup flag, the table's stamps and the stream's identity set alone", changes)
		}
		if h.stream(t, "KV_envoy_presence").AllowRollup {
			t.Fatalf("after the apply KV_envoy_presence still allows rollup headers")
		}
		requirePresent(t, kv)
	})
}

func requirePresent(t *testing.T, kv nats.KeyValue) {
	t.Helper()
	entry, err := kv.Get(presenceKey)
	if err != nil {
		t.Fatalf("get %s: %v", presenceKey, err)
	}
	if string(entry.Value()) != "present" {
		t.Fatalf("%s holds %q, want %q", presenceKey, entry.Value(), "present")
	}
}
