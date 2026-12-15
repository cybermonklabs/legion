package storetest

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// deliveryProvenanceBase is the newest migration main had when the deploy provenance tables were
// written: a database through it holds the delivery schema the release before them writes.
const deliveryProvenanceBase = "20261215080501"

// deliveryProvenanceBaseKey is the key of the template OpenBeforeDeliveryProvenance clones.
const deliveryProvenanceBaseKey = "this tree's runner through " + deliveryProvenanceBase + " (storetest.OpenBeforeDeliveryProvenance)"

// OpenBeforeDeliveryProvenance returns a store carrying every embedded migration through
// deliveryProvenanceBase and none after it, as the release before the deploy provenance tables
// leaves a database. A test writes the rows that release wrote, then calls Migrate, as the next
// release's boot does. Each call clones a template made once (OpenFrom), on which the runner then
// runs each of templateSteps, as on Open's (migrateWith). It skips t when
// DISPATCH_TEST_DATABASE_URL is unset.
func OpenBeforeDeliveryProvenance(t testing.TB) *store.Store {
	t.Helper()
	return OpenFrom(t, deliveryProvenanceBaseKey, func(databaseURL string) error {
		set, err := deliveryProvenanceBaseSet()
		if err != nil {
			return err
		}
		return migrateWith(databaseURL, set)
	})
}

// deliveryProvenanceBaseSet is the embedded set without every file whose version is above
// deliveryProvenanceBase. It refuses a set that holds no file of that version, or none above it,
// since a set made from it would not be the base release's or would leave nothing for Migrate.
func deliveryProvenanceBaseSet() (fs.FS, error) {
	embedded := store.Migrations()
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		return nil, fmt.Errorf("list the embedded migrations: %w", err)
	}
	set := fstest.MapFS{}
	base, above := false, false
	for _, entry := range entries {
		name := entry.Name()
		version, _, _ := strings.Cut(name, "_")
		switch {
		case version > deliveryProvenanceBase:
			above = true
			continue
		case version == deliveryProvenanceBase:
			base = true
		}
		data, err := fs.ReadFile(embedded, "migrations/"+name)
		if err != nil {
			return nil, fmt.Errorf("read the embedded migration %s: %w", name, err)
		}
		set["migrations/"+name] = &fstest.MapFile{Data: data}
	}
	if !base || !above {
		return nil, fmt.Errorf("the embedded migrations hold a file of %s %t and one above it %t, want both", deliveryProvenanceBase, base, above)
	}
	return set, nil
}
