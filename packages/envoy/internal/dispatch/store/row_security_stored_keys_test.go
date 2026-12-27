package store

import (
	"errors"
	"flag"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const storedRowsHoldTheirKeys = 20261229095900

var updateStoredKeys = flag.Bool("update-stored-keys", false, "write the migration that asks every keyed row for its keys")

func TestTheStoredKeysMigrationMatchesItsGenerator(t *testing.T) {
	const path = "migrations/20261229095900_stored_rows_hold_their_keys.up.sql"
	const header = `-- 20261229095900_stored_rows_hold_their_keys.up.sql
--
-- Gives the built-in rows of the graph their keys, then refuses a database in which any stored row still
-- lacks its own, before a later migration of this release changes anything. Such a row is left where the
-- key fill of the release before has not finished. A new database holds only the built-in ones: migrations
-- wrote them before the tables had stamps, and its first fill runs after the last migration. So this asks
-- the rows and not key_fills. Apart from the built-in rows it only reads, and it locks out nobody.
`
	rendered, err := RowSecurityStoredKeysSQL(RowSecurityClasses)
	if err != nil {
		t.Fatal(err)
	}
	if *updateStoredKeys {
		if err := os.WriteFile(path, []byte(header+rendered), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	held, err := os.ReadFile(path)
	if err != nil || string(held) != header+rendered {
		t.Fatalf("%s differs from its generator (%v); write it with -run %s -update-stored-keys", path, err, t.Name())
	}
}

func TestAStoredRowWithoutItsKeysStopsTheReleaseBeforeItChangesAnything(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, migrationBefore(t, storedRowsHoldTheirKeys))
	run := func() error { return database.migrate(t.Context(), migrationsThrough(t, dropPullRequestTexts)) }
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('KEYS', 'Keys', 'alice')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, created_by, rank) values ('KEYS-1', 'KEYS', 1, 'Keyed', '{"kind":"user","id":"alice"}', 'a')`)
	changeRow(t, database, `insert into comments (issue_key, author, body) values ('KEYS-1', '{"kind":"user","id":"alice"}', 'keyed')`)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`alter table comments disable trigger user`,
			`update comments set project_key = null, owner = null, parties = null, target_project_keys = null`,
			`alter table comments enable trigger user`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update key_fills set started_at = coalesce(started_at, now()), done_at = now()`)
	var refused *pgconn.PgError
	if err := run(); !errors.As(err, &refused) || refused.Code != pgerrcode.ObjectNotInPrerequisiteState || !strings.HasPrefix(refused.Message, "comments holds a row without its keys") {
		t.Fatalf("the release beside a comment without its keys returned %v, want its refusal", err)
	}
	if standing := standingMergedTables(t, database); !slices.Equal(standing, mergedDeliveryTables) {
		t.Fatalf("after the refusal %q stand, want all seven old tables", standing)
	}
	changeRow(t, database, `update comments set body = body || ' again'`)
	if err := run(); err != nil {
		t.Errorf("the release once an ordinary update gave the comment its keys: %v", err)
	}
}
