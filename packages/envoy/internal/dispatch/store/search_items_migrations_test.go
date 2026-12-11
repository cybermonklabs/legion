package store

import (
	"context"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The search table's first migration, 20261201082431, creates search_items and the fill's record.
const searchItemsTableVersion = 20261201082431

// What each of the two migrations locks above ACCESS SHARE, as pgmigrate.TouchedTables reads it
// from the text. 20261201082431 creates two tables and inserts the fill's one row: the only table
// it names is that new record, which no session can already hold, and the item tables it reads to
// decide whether the fill is owed are read under ACCESS SHARE alone, which waits behind nothing
// but an ACCESS EXCLUSIVE. 20261201082432 touches the six tables whose triggers it creates, which
// is the lock window the test below holds to an order; its queue is a create table naming no
// table, and it declares no foreign key, which would have named the table it points at.
//
// Negative control: a `references` in either migration, or an update of an item table in the
// first, adds a name to its list; seen failing with `references issues (key)` on the first
// migration's issue_key.
func TestSearchItemsMigrationsTouchOnlyWhatTheyMustLock(t *testing.T) {
	t.Parallel()
	for _, migration := range []struct {
		name string
		file string
		want []string
	}{
		{"20261201082431, the table and the fill's record", "20261201082431_search_items.up.sql", []string{"search_items_fill"}},
		{
			"20261201082432, the queue and its six triggers", "20261201082432_search_items_queue.up.sql",
			[]string{"artifacts", "asks", "comments", "document_search", "issues", "messages"},
		},
	} {
		t.Run(migration.name, func(t *testing.T) {
			sql, err := migrationFiles.ReadFile("migrations/" + migration.file)
			if err != nil {
				t.Fatalf("read %s: %v", migration.file, err)
			}
			if touched := pgmigrate.TouchedTables(string(sql)); !slices.Equal(touched, migration.want) {
				t.Fatalf("%s touches %v, want %v", migration.file, touched, migration.want)
			}
		})
	}

	// The one table 20261201082431 names is its own: on a database at the migration before it,
	// no relation of that name exists, so the migration locks no table that a session could
	// already be using.
	sql, err := migrationFiles.ReadFile("migrations/20261201082431_search_items.up.sql")
	if err != nil {
		t.Fatalf("read 20261201082431: %v", err)
	}
	store := openMigratedTestStore(t, migrationBefore(t, searchItemsTableVersion))
	for _, table := range pgmigrate.TouchedTables(string(sql)) {
		var exists bool
		if err := store.Pool.QueryRow(context.Background(), `select to_regclass($1) is not null`, table).Scan(&exists); err != nil {
			t.Fatalf("look up %s: %v", table, err)
		}
		if exists {
			t.Errorf("20261201082431 locks %s, which exists before it applies: it must lock no existing table above ACCESS SHARE", table)
		}
	}
}

// 20261201082432 takes its six locks in the order its header states - artifacts, asks,
// comments, issues, messages, then document_search - so that one transaction takes the six in one
// window instead of six migrations taking one each, and the tables it shares with
// 20261101182522 are locked in that migration's order. The order is the migration's own claim
// about itself, and this holds the file to it.
//
// Negative control: swapping two of the create trigger statements fails here; seen failing with
// the issues trigger created before the comments one.
func TestSearchItemsQueueTriggersLockTheirTablesInOneOrder(t *testing.T) {
	t.Parallel()
	sql, err := migrationFiles.ReadFile("migrations/20261201082432_search_items_queue.up.sql")
	if err != nil {
		t.Fatalf("read 20261201082432: %v", err)
	}
	text := string(sql)
	placed := -1
	for _, trigger := range []struct{ name, table string }{
		{"artifacts_search_items_queue", "artifacts"},
		{"asks_search_items_queue", "asks"},
		{"comments_search_items_queue", "comments"},
		{"issues_search_items_queue", "issues"},
		{"messages_search_items_queue", "messages"},
		{"document_search_items_queue", "document_search"},
	} {
		statement := regexp.MustCompile(`(?s)create trigger ` + trigger.name + `\s.*? on ` + trigger.table + `\s`)
		at := statement.FindStringIndex(text)
		if at == nil {
			t.Fatalf("20261201082432 creates no trigger %s on %s", trigger.name, trigger.table)
		}
		if at[0] < placed {
			t.Fatalf("20261201082432 creates its trigger %s at %d, before the one above it at %d", trigger.name, at[0], placed)
		}
		placed = at[0]
	}
}
