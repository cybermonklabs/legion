package storetest

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const olderUpkeepRemovalMigration = 20270101203000

// FinishOlderUpkeepRemoval leaves the empty database that an earlier build migrated as that build's server leaves it: search
// upkeep is active and the older one is gone. This build refuses to migrate such a database once it holds content before that.
func FinishOlderUpkeepRemoval(t testing.TB, emptyOfEarlierBuild string) {
	t.Helper()
	if err := removeOlderUpkeep(t.Context(), emptyOfEarlierBuild); err != nil {
		t.Fatal(err)
	}
}

func removeOlderUpkeep(ctx context.Context, emptyOfEarlierBuild string) error {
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
		if m.Version < olderUpkeepRemovalMigration || m.Version > 20270101203006 {
			continue
		}
		if _, err := conn.Exec(ctx, m.SQL); err != nil {
			return fmt.Errorf("leave the earlier build's empty database as its removal of the older search upkeep does (%s): %w", m.Name, err)
		}
	}
	return nil
}
