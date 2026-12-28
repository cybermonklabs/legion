package deliverytest

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func Seed(t testing.TB, pool *store.Pool, spec deliveryseed.Spec) deliveryseed.Fixture {
	t.Helper()
	started := time.Now()
	fixture, err := deliveryseed.Write(t.Context(), pool, spec)
	if err != nil {
		t.Fatalf("seed the delivery history: %v", err)
	}
	t.Logf("%s; written in %s", fixture.Summary(), time.Since(started).Round(time.Millisecond))
	return fixture
}
