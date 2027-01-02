package health

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/healthtest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
)

type faultyCache struct {
	kvCache
	watch, ping error
}

func (c faultyCache) WatchErr() error { return c.watch }

func (c faultyCache) Ping() error     { return c.ping }
func (c faultyCache) NeedsRead() bool { return false }

func TestAMissingBucketDoesNotHideAnotherFailureFromHealthz(t *testing.T) {
	t.Parallel()
	client := parttest.OwningClient(t)
	ci := healthtest.OpenReadyCIStore(t, client)
	if err := client.JS().DeleteKeyValue(bus.CIStateBucket); err != nil {
		t.Fatalf("delete the CI bucket: %v", err)
	}
	missing := &MissingBuckets{}
	checkCopiedBuckets(t.Context(), logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{}), client.JS(), CopiedBuckets(true), missing)
	deps := &Parts{Client: client, CIStore: ci, Caches: Caches(ci, missing)}
	if code, health := askHealthz(t, healthzOf(deps, missing)); code != http.StatusOK || health.Status != listenerwire.HealthDegraded || !strings.Contains(health.Error, bus.CIStateBucket) {
		t.Fatalf("/healthz with the CI bucket missing and every other check passing = %d %+v, want 200 degraded naming %s", code, health, bus.CIStateBucket)
	}

	deps.Caches = append(deps.Caches, Cache{name: "other", cache: faultyCache{watch: errors.New("the other cache's watcher stopped")}, missing: missing})
	if code, health := askHealthz(t, healthzOf(deps, missing)); code != http.StatusServiceUnavailable || !strings.Contains(health.Error, "other KV watcher") {
		t.Fatalf("/healthz with the CI bucket missing and another cache's watcher ended = %d %+v, want 503 for that watcher", code, health)
	}
}

func TestHealthzReadsWhetherAFaultyCachesBucketIsMissing(t *testing.T) {
	t.Parallel()
	for _, fault := range []struct {
		name, kept string
		cache      faultyCache
		code       int
	}{
		{"the watcher ended", "CI KV watcher unavailable: ", faultyCache{watch: errors.New("the bucket was deleted under its watcher")}, http.StatusServiceUnavailable},
		{"the ping found no stream", "CI KV unavailable: ", faultyCache{ping: natsgo.ErrStreamNotFound}, http.StatusOK},
	} {
		t.Run(fault.name, func(t *testing.T) {
			t.Parallel()
			client := parttest.OwningClient(t)
			healthtest.OpenReadyCIStore(t, client)
			missing := &MissingBuckets{}
			handler := healthzOf(&Parts{Client: client, Caches: []Cache{
				{name: "CI", cache: fault.cache, buckets: []string{bus.CIStateBucket}, missing: missing},
			}}, missing)
			if code, health := askHealthz(t, handler); code != fault.code || len(health.MissingBuckets) != 0 || !strings.HasPrefix(health.Error, fault.kept) {
				t.Fatalf("/healthz with the cache's bucket still there = %d %+v, want %d starting %q and no missing bucket", code, health, fault.code, fault.kept)
			}
			if err := client.JS().DeleteKeyValue(bus.CIStateBucket); err != nil {
				t.Fatalf("delete the CI bucket: %v", err)
			}
			if code, health := askHealthz(t, handler); code != http.StatusOK || health.Status != listenerwire.HealthDegraded || !slices.Equal(health.MissingBuckets, []string{bus.CIStateBucket}) {
				t.Fatalf("/healthz with the cache's bucket deleted = %d %+v, want 200 degraded naming [%s]", code, health, bus.CIStateBucket)
			}
		})
	}
}
