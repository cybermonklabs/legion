package store

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The two migrations of INFRA-7142's search table: 20261201082431 creates search_items and the
// fill's record, and 20261201082432 creates the worker's queue and the six triggers that fill it.
const (
	searchItemsTableVersion = 20261201082431
	searchItemsQueueVersion = 20261201082432
)

// shippedVersionBefore is the newest migration of the shipped set below version: the state a
// deployed database is in when the release carrying version deploys.
func shippedVersionBefore(t *testing.T, version int) int {
	t.Helper()
	before := 0
	for _, migration := range shippedMigrations(t) {
		if migration.Version < version && migration.Version > before {
			before = migration.Version
		}
	}
	if before == 0 {
		t.Fatalf("the shipped set holds no migration below %d", version)
	}
	return before
}

// 20261201082432 is its lock_timeout set, the queue's create table, six functions and six
// triggers, and nothing else, which is what lets one migration carry all six triggers: the
// pre-deploy census refuses any migration that locks a table above its size limit, and the
// exemption that lifts the limit is per migration, not per table. No statement in it reads a
// row, so the time it holds its locks does not grow with any of the six tables (pgmigrate
// tableSizeExemption). The limit is injected at one byte so the test needs no gigabyte, over a
// database at 20261201082431, where every item table is already above that.
//
// Negative control: a statement of another kind in the migration - a write of the queue from
// the issues it already holds, say - takes the exemption away, and the census refuses it at the
// one-byte limit; seen failing with `insert into search_items_queue ... select ... from issues`
// added after the triggers.
func TestCensusExemptsTheSearchItemsQueueFromTheTableLimit(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, searchItemsTableVersion)
	report, err := census(context.Background(), store.Pool.Config().ConnString(),
		migrationsThrough(t, searchItemsQueueVersion), pgmigrate.CensusOptions{TableLimit: 1})
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	if report.Refused() {
		t.Errorf("the search items queue and its triggers were refused: %v", refusals(report))
	}
	const exemption = "set and create table and create function and create trigger"
	if len(report.Pending) != 1 || report.Pending[0].TableSizeExemption != exemption {
		t.Errorf("pending = %+v, want 20261201082432 alone, exempt as its %s", report.Pending, exemption)
	}
	if out := reportText(report); !strings.Contains(out, "touches comments: ") ||
		!strings.Contains(out, "from which the migration is exempt because its statements are only "+exemption) {
		t.Errorf("report:\n%s", out)
	}
}

// What each of the two migrations locks above ACCESS SHARE, read as the census reads it.
// 20261201082431 creates two tables and inserts the fill's one row: the only table it names is
// that new record, which no session can already hold, and the item tables it reads to decide
// whether the fill is owed are read under ACCESS SHARE alone, which waits behind nothing but an
// ACCESS EXCLUSIVE. 20261201082432 touches the six tables whose triggers it creates, which is the
// lock window the test below holds to an order; its queue is a create table naming no table, and
// it declares no foreign key, which would have named the table it points at.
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
	store := openMigratedTestStore(t, shippedVersionBefore(t, searchItemsTableVersion))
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
