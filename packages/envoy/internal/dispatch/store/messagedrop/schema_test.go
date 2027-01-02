//go:build testhooks

package messagedrop_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/dispatch/store/messagedrop"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const theLastMigration = 20270102021000

func schemaOf(t *testing.T, database *store.Store) string {
	t.Helper()
	dump, err := dbcompare.SchemaDump(testwait.Context(t), database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	return pgmigrate.WithoutComments(dump)
}

func TestANewDatabaseHasTheSchemaThatTheStepLeaves(t *testing.T) {
	t.Parallel()
	unused, served := storetest.OpenThrough(t, theLastMigration), map[string]*store.Store{
		"a database with messages": migrated(t, "release_one_rows.sql"), "a database that a server has used, without a message": storetest.OpenThrough(t, beforeTheMigration),
	}
	want := schemaOf(t, unused)
	for name, database := range served {
		run(t, database, `insert into server_build_announcements (commit) values ('the-build-before')`)
		if err := database.Migrate(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		if !read[bool](t, database, tablesStand) {
			t.Errorf("%s: the migrations dropped the tables, and a server of the build before can still run", name)
		}
		drop(t, database)
		if diff := dbcompare.SchemaDiff(schemaOf(t, database), want); diff != "" {
			t.Errorf("%s: the schema after the step (-) against the schema of a new database (+):\n%s", name, diff)
		}
	}
	migration, err := store.MigrationText(theLastMigration)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"free.sql": messagedrop.FreeSQL, "drop.sql": messagedrop.DropSQL, "validate.sql": messagedrop.ValidateSQL} {
		if !strings.Contains(migration, strings.TrimSpace(text)) {
			t.Errorf("the last migration does not hold %s as it is", name)
		}
	}
}

func TestNoDatabaseObjectNamesAMessageTable(t *testing.T) {
	t.Parallel()
	namedIn := func(database *store.Store) []string {
		named, err := messagedrop.Named(t.Context(), database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return named
	}
	before := namedIn(migrated(t, "release_one_rows.sql"))
	for _, name := range []string{"table messages", "column post_body_history.message_id", "function messages_row_security_stamp()", "index item_person_mentions_message"} {
		if !slices.Contains(before, name) {
			t.Errorf("before the drop, the search does not find the %s", name)
		}
	}
	for _, name := range namedIn(storetest.Open(t)) {
		t.Errorf("the %s names a message table, or a column that names a message, and these are gone", name)
	}
}

func TestNoIndexIsOwedOnATableThatIsGone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	owed, err := database.OwableIndexes()
	if err != nil || len(owed) == 0 {
		t.Fatalf("read the owed indexes: %d, %v", len(owed), err)
	}
	for _, index := range owed {
		if !read[bool](t, database, `select to_regclass($1) is not null`, index.Schema+"."+index.Table) {
			t.Errorf("%s is owed, and its table %s is gone", index.Name(), index.Table)
		}
	}
}
