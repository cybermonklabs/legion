package storetest

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// FinishOlderUpkeepRemoval leaves the empty database that an earlier build migrated as that build's server leaves it: search
// upkeep is active and the older one is gone. This build refuses to migrate such a database once it holds content before that.
func FinishOlderUpkeepRemoval(t testing.TB, emptyOfEarlierBuild string) {
	t.Helper()
	if err := RemoveOlderUpkeep(t.Context(), emptyOfEarlierBuild); err != nil {
		t.Fatal(err)
	}
}

// RemoveOlderUpkeep is FinishOlderUpkeepRemoval for a template's maker, which outlives the test that asks for the template.
func RemoveOlderUpkeep(ctx context.Context, emptyOfEarlierBuild string) error {
	conn, err := pgx.Connect(ctx, emptyOfEarlierBuild)
	if err != nil {
		return fmt.Errorf("connect to the earlier build's empty database: %w", err)
	}
	defer conn.Close(ctx)
	migrations, err := store.EmbeddedMigrations()
	if err != nil {
		return err
	}
	for _, m := range migrations {
		if m.Version < 20270101203000 || m.Version > 20270101203006 {
			continue
		}
		if _, err := conn.Exec(ctx, m.SQL); err != nil {
			return fmt.Errorf("leave the earlier build's empty database as its removal of the older search upkeep does (%s): %w", m.Name, err)
		}
	}
	return nil
}
