package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
)

// agentTokenExpiryVersion is the migration that gives each personal token an expiry.
const agentTokenExpiryVersion = 20261202060032

// TestTheExpiryMigrationGivesEachTokenNinetyDaysAndAnOldMintTheDefault: on a database at the
// migration before it, holding a token that writes and a read-only one, the census counts no row,
// and after the migration each token's expires_at is 90 days after the migration's own now(), the
// applied_at its version record took in the migration's transaction. Then the mint of the release
// before, which names no expires_at (`insert into agent_tokens (owner, name, token_hash, prefix,
// scopes)`, and the same into agent_read_tokens), gets 90 days after its own now() from the
// column's default, and an insert that names a null expiry is refused, since the column is not
// null.
func TestTheExpiryMigrationGivesEachTokenNinetyDaysAndAnOldMintTheDefault(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, agentTokenExpiryVersion-1)
	tables := []struct {
		table  string
		scopes []string
	}{
		{"agent_tokens", []string{"person", "approve"}},
		{"agent_read_tokens", []string{"read"}},
	}
	for _, table := range tables {
		if err := insertAgentTokenRow(ctx, store, table.table, "minted before the migration", table.scopes); err != nil {
			t.Fatalf("seed a token of %s before the migration: %v", table.table, err)
		}
	}

	if got := censusCount(t, store, agentTokenExpiryVersion); got != 0 {
		t.Fatalf("census = %d, want 0: the migration rewrites no row", got)
	}
	if err := store.migrate(ctx, migrationsThrough(t, agentTokenExpiryVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", agentTokenExpiryVersion, err)
	}
	var applied time.Time
	if err := store.Pool.QueryRow(ctx, `select applied_at from schema_migrations where version = $1`, agentTokenExpiryVersion).Scan(&applied); err != nil {
		t.Fatalf("read when the migration ran: %v", err)
	}

	for _, table := range tables {
		var expiresAt time.Time
		var ninetyDays bool
		if err := store.Pool.QueryRow(ctx, `
			select expires_at, expires_at = $2::timestamptz + interval '90 days'
			from `+table.table+` where name = $1
		`, "minted before the migration", applied).Scan(&expiresAt, &ninetyDays); err != nil {
			t.Fatalf("read the expiry of %s's token minted before the migration: %v", table.table, err)
		}
		if !ninetyDays {
			t.Errorf("%s's token minted before the migration expires at %s, want 90 days after the migration ran at %s",
				table.table, expiresAt.UTC().Format(time.RFC3339Nano), applied.UTC().Format(time.RFC3339Nano))
		}

		// The release before's mint, which names no expires_at.
		if err := insertAgentTokenRow(ctx, store, table.table, "minted by the release before", table.scopes); err != nil {
			t.Fatalf("the release before's mint into %s after the migration: %v", table.table, err)
		}
		var createdAt time.Time
		if err := store.Pool.QueryRow(ctx, `
			select created_at, expires_at, expires_at = created_at + interval '90 days'
			from `+table.table+` where name = $1
		`, "minted by the release before").Scan(&createdAt, &expiresAt, &ninetyDays); err != nil {
			t.Fatalf("read the expiry of %s's token the release before minted: %v", table.table, err)
		}
		if !ninetyDays {
			t.Errorf("%s's token the release before minted at %s expires at %s, want 90 days after its mint",
				table.table, createdAt.UTC().Format(time.RFC3339Nano), expiresAt.UTC().Format(time.RFC3339Nano))
		}

		_, err := store.Pool.Exec(ctx, `insert into `+table.table+` (owner, name, token_hash, prefix, scopes, expires_at)
			values ('alice', 'a null expiry', $1, 'probe', $2, null)`, []byte(table.table+" a null expiry"), table.scopes)
		if !ReadSQLState(err).Is(pgerrcode.NotNullViolation) {
			t.Errorf("an insert into %s naming a null expiry: %v, want SQLSTATE 23502 (not null)", table.table, err)
		}
	}
}
