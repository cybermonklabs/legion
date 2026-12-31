package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

// The migration that gives a pull request one head row fails over two rows that differ in the case of
// their repository alone, names their key and records no version. Once one of them is gone it builds a
// valid index in place of the leftover of the failed build, keeps that index on a retry after a version
// record that failed, and refuses a second spelling from then on.
func TestTheOneRowMigrationRefusesTwoSpellingsOfAPullRequest(t *testing.T) {
	t.Parallel()
	const before, version, index = 20261228150503, 20261229000827, "pull_request_heads_one_row"
	ctx := context.Background()
	store := openMigratedTestStore(t, before)
	insert := func(repo string) error {
		_, err := store.Pool.Exec(ctx, "insert into pull_request_heads (repo, number, head_sha, state) values ($1, 7, 'a', 'open')", repo)
		return err
	}
	for _, repo := range []string{"Acme/Widgets", "acme/widgets"} {
		if err := insert(repo); err != nil {
			t.Fatalf("store the row of %s: %v", repo, err)
		}
	}
	apply := func() error {
		migrations := shippedMigrations(t)
		for _, migration := range migrations {
			if migration.Version == version {
				return store.applyMigration(ctx, migrations, migration)
			}
		}
		t.Fatalf("the shipped set holds no migration %d", version)
		return nil
	}

	err := apply()
	if !ReadSQLState(err).Is(pgerrcode.UniqueViolation) || !strings.Contains(err.Error(), "(lower(repo), number)=(acme/widgets, 7) is duplicated") {
		t.Fatalf("the migration over two spellings = %v, want the unique violation that names their key", err)
	}
	if got := schemaVersion(t, store); got != before {
		t.Fatalf("the failed build left schema version %d, want %d", got, before)
	}
	leftover, valid, found := indexValidity(t, store, index)
	if found && valid {
		t.Fatalf("the failed build left %s valid", index)
	}

	if _, err := store.Pool.Exec(ctx, "delete from pull_request_heads where repo = 'acme/widgets'"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `
		create function refuse_version() returns trigger language plpgsql as $$
		begin raise exception 'the version record is refused'; end $$;
		create trigger refuse_version before insert on schema_migrations for each row execute function refuse_version()`); err != nil {
		t.Fatal(err)
	}
	if err := apply(); err == nil || !strings.Contains(err.Error(), "the version record is refused") {
		t.Fatalf("the migration once one row is gone = %v, want the build to stand and its version record refused", err)
	}
	built, valid, found := indexValidity(t, store, index)
	if !found || !valid || built == leftover {
		t.Fatalf("after the retry %s is oid %d, valid %t, found %t; want a valid index other than the leftover %d", index, built, valid, found, leftover)
	}
	if got := schemaVersion(t, store); got != before {
		t.Fatalf("the refused record left schema version %d, want %d", got, before)
	}
	if _, err := store.Pool.Exec(ctx, "drop trigger refuse_version on schema_migrations"); err != nil {
		t.Fatal(err)
	}
	if err := apply(); err != nil {
		t.Fatalf("the migration over its own valid index: %v", err)
	}
	if kept, valid, found := indexValidity(t, store, index); !found || !valid || kept != built {
		t.Errorf("the last retry left %s as oid %d, valid %t, found %t; want the index %d kept", index, kept, valid, found, built)
	}
	if got := schemaVersion(t, store); got != version {
		t.Errorf("after the last retry the schema version is %d, want %d", got, version)
	}
	if err := insert("acme/Widgets"); !ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
		t.Errorf("a third spelling = %v, want the index to refuse it", err)
	}
}
