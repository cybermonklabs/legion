package topology_test

import (
	"slices"
	"testing"

	"github.com/nats-io/nats.go"

	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// A row that declares atomic batch publishes (topology.Store.AllowAtomic), envoy_fanout's, is made
// with allow_atomic on, which nats.go's StreamConfig cannot carry; Check then names no difference
// of it, and a second Apply sends no request, returns no change and leaves allow_atomic on. On a
// hub whose stream lacks the key, as a create through nats.go leaves it, Check names allow_atomic,
// declared true, and Apply turns it on.
func TestAnAtomicRowsStreamTakesAtomicBatchesAndKeepsThem(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	stores := []topology.Store{topology.FanoutStateFixedSettings()}
	name := stores[0].Name()
	requireAtomic := func(when string) {
		t.Helper()
		if held := h.rawConfig(t, "$JS.API.STREAM.INFO."+name)["allow_atomic"]; string(held) != "true" {
			t.Fatalf("%s, %s holds allow_atomic %s, want true", when, name, showJSON(held))
		}
	}

	h.applied(t, stores)
	requireAtomic("after the apply that made it")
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
	requireAtomic("after the second apply")

	h.remakeStream(t, name, func(*nats.StreamConfig) {})
	want := reconcile.Difference{Stream: name, Field: "allow_atomic", Declared: "true", Deployed: "absent"}
	if differences := h.check(t, stores); !slices.Equal(differences, []reconcile.Difference{want}) {
		t.Fatalf("Check of the stream made without allow_atomic named %v, want only %v", differences, want)
	}
	changes, err = h.apply(t, stores)
	if err != nil {
		t.Fatalf("the apply over the stream made without allow_atomic: %v", err)
	}
	if want := (reconcile.Change{Stream: name, Field: "allow_atomic", From: "absent", To: "true"}); !slices.Equal(changes, []reconcile.Change{want}) {
		t.Fatalf("the apply over the stream made without allow_atomic returned %v, want only %v", changes, want)
	}
	requireAtomic("after the apply over the stream made without it")
	if differences := h.check(t, stores); len(differences) > 0 {
		t.Fatalf("Check after that apply named %v, want no difference", differences)
	}
}
