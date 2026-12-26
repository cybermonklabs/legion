package topology_test

import (
	"slices"
	"testing"

	"github.com/nats-io/nats.go"

	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// A bucket row that takes per-message TTLs (topology.Store.AllowMsgTTL), envoy_fanout's, is made
// with allow_msg_ttl on, which nats.go's KeyValueConfig cannot state; Check then names no
// difference of it, and a second Apply sends no request, returns no change and leaves
// allow_msg_ttl on. On a hub whose stream was made with per-message TTLs off, Check names
// allow_msg_ttl, declared true, beside the allow_atomic such a create also leaves out, and Apply
// turns both on.
func TestAMessageTTLRowsStreamTakesPerMessageTTLsAndKeepsThem(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	stores := []topology.Store{topology.FanoutStateFixedSettings()}
	name := stores[0].Name()
	requireTTLs := func(when string) {
		t.Helper()
		if held := h.rawConfig(t, "$JS.API.STREAM.INFO."+name)["allow_msg_ttl"]; string(held) != "true" {
			t.Fatalf("%s, %s holds allow_msg_ttl %s, want true", when, name, showJSON(held))
		}
	}

	h.applied(t, stores)
	requireTTLs("after the apply that made it")
	if differences := h.check(t, stores); len(differences) > 0 {
		t.Fatalf("Check of the stream the apply made named %v, want no difference", differences)
	}
	watch := h.watchWrites(t)
	changes, err := h.apply(t, stores)
	if err != nil {
		t.Fatalf("the second apply: %v", err)
	}
	watch.requireNone(t, "the second apply")
	if len(changes) > 0 {
		t.Fatalf("the second apply returned %v, want no change", changes)
	}
	requireTTLs("after the second apply")

	h.remakeStream(t, name, func(c *nats.StreamConfig) { c.AllowMsgTTL = false })
	want := []reconcile.Difference{
		{Stream: name, Field: "allow_atomic", Declared: "true", Deployed: "absent"},
		{Stream: name, Field: "allow_msg_ttl", Declared: "true", Deployed: "false"},
	}
	if differences := h.check(t, stores); !slices.Equal(differences, want) {
		t.Fatalf("Check of the stream made with per-message TTLs off named %v, want %v", differences, want)
	}
	changes, err = h.apply(t, stores)
	if err != nil {
		t.Fatalf("the apply over the stream made with per-message TTLs off: %v", err)
	}
	wantChanges := []reconcile.Change{
		{Stream: name, Field: "allow_atomic", From: "absent", To: "true"},
		{Stream: name, Field: "allow_msg_ttl", From: "false", To: "true"},
	}
	if !slices.Equal(changes, wantChanges) {
		t.Fatalf("the apply over the stream made with per-message TTLs off returned %v, want %v", changes, wantChanges)
	}
	requireTTLs("after the apply over the stream made with them off")
	if differences := h.check(t, stores); len(differences) > 0 {
		t.Fatalf("Check after that apply named %v, want no difference", differences)
	}
}
