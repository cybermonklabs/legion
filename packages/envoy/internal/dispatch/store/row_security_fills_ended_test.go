package store

import (
	"errors"
	"flag"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

const keyFillsEnded = 20261229095900

var updateKeyFillsEnded = flag.Bool("update-key-fills-ended", false, "write the migration that asks whether every key fill has ended")

func TestTheFillsEndedMigrationMatchesItsGenerator(t *testing.T) {
	const path = "migrations/20261229095900_key_fills_ended.up.sql"
	const header = `-- 20261229095900_key_fills_ended.up.sql
--
-- Refuses a database that holds work while a key fill of the release before has not ended, before a later
-- migration of this release changes anything. It then gives the built-in rows of the graph their keys: migrations
-- wrote them before the tables had stamps, and the first fill of a new database runs after its last migration.
`
	want := header + keyFillsEndedSQL() + builtInRowKeysSQL(RowSecurityClasses)
	if *updateKeyFillsEnded {
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	held, err := os.ReadFile(path)
	if err != nil || string(held) != want {
		t.Fatalf("%s differs from its generator (%v); write it with -run %s -update-key-fills-ended", path, err, t.Name())
	}
}

func TestTheReleaseWaitsForTheKeyFillsOfADatabaseThatHoldsWork(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, migrationBefore(t, keyFillsEnded))
	run := func() error { return database.migrate(t.Context(), migrationsThrough(t, dropPullRequestTexts)) }
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('KEYS', 'Keys', 'alice')`)
	var refused *pgconn.PgError
	if err := run(); !errors.As(err, &refused) || refused.Code != pgerrcode.ObjectNotInPrerequisiteState || !strings.HasPrefix(refused.Message, "the key fill of ") {
		t.Fatalf("the release beside an unfinished key fill returned %v, want its refusal", err)
	}
	if standing := standingMergedTables(t, database); !slices.Equal(standing, mergedDeliveryTables) {
		t.Fatalf("after the refusal %q stand, want all seven old tables", standing)
	}
	if err := database.FillKeys(t.Context(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	var later []string
	for _, fill := range laterSessionFills() {
		later = append(later, fill.progress)
	}
	changeRow(t, database, `delete from key_fills where table_name = any('{`+strings.Join(later, ",")+`}')`)
	if err := run(); err != nil {
		t.Errorf("the release once every key fill of the release before has ended: %v", err)
	}
	if done, err := database.KeyFillsDone(t.Context()); err != nil || done {
		t.Errorf("KeyFillsDone before this release's own fills answers %t (%v), want false", done, err)
	}
}

func TestANewDatabasesBuiltInRowsHoldTheirKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, table := range []string{"graph_nodes", "graph_tuples"} {
		var rows, unfilled int
		if err := database.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where `+RowSecurityClasses.unfilledRow(table, "t")+`) from public.`+table+` t`).Scan(&rows, &unfilled); err != nil {
			t.Fatal(err)
		}
		if rows == 0 || unfilled != 0 {
			t.Errorf("a new database holds %d rows of %s, %d of them without keys; want some, and each with its keys", rows, table, unfilled)
		}
	}
}
