package storetest

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// FinishOlderUpkeepRemoval leaves the empty database that an earlier build migrated as that build's server leaves it: search
// upkeep is active and the older one is gone. This build refuses to migrate such a database once it holds content before that.
func FinishOlderUpkeepRemoval(t testing.TB, emptyOfEarlierBuild string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), emptyOfEarlierBuild)
	if err != nil {
		t.Fatalf("connect to the earlier build's empty database: %v", err)
	}
	defer conn.Close(t.Context())
	migrations, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.Version < 20270101203000 || m.Version > 20270101203006 {
			continue
		}
		if _, err := conn.Exec(t.Context(), m.SQL); err != nil {
			t.Fatalf("leave the earlier build's empty database as its removal of the older search upkeep does (%s): %v", m.Name, err)
		}
	}
}
