package refs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheScopeCacheManifestIsTheMigrations(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var manifest string
	if err := database.Pool.QueryRow(t.Context(), store.ScopeCacheManifestSQL).Scan(&manifest); err != nil {
		t.Fatal(err)
	}
	if manifest != store.ScopeCacheManifest {
		t.Fatalf("a database this build migrated holds scope-cache triggers, functions and indexes as manifest %q, and ScopeCacheManifest is %q: set ScopeCacheManifest to the observed value only after reviewing its dependencies", manifest, store.ScopeCacheManifest)
	}
}
