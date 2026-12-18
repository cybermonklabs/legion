package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// What each of the three migrations locks above ACCESS SHARE, as pgmigrate.TouchedTables reads it
// from the text. The queue's own migration is one create table, which names no table a session
// could already hold, and it declares no foreign key, which would have named the table it points
// at; the columns migration touches the one small table it alters; and the triggers migration
// touches the four item tables and document_search, which is the lock window the test below holds
// to an order.
func TestTheSearchTermQueueMigrationsTouchOnlyWhatTheyMustLock(t *testing.T) {
	t.Parallel()
	for _, migration := range []struct {
		name string
		file string
		want []string
	}{
		{"20261101182508, the queue", "20261101182508_search_term_queue.up.sql", nil},
		{"20261101182515, the snapshot columns", "20261101182515_search_term_totals_snapshot.up.sql", []string{"search_term_totals"}},
		{
			"20261101182522, the five triggers", "20261101182522_search_term_queue_triggers.up.sql",
			[]string{"asks", "comments", "document_search", "issues", "messages"},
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
}

// 20261101182522 takes its five locks in one fixed order - asks, comments, issues, messages,
// then document_search - so that one transaction takes the five in one window instead of five
// migrations taking one each, and always in that order, so two migrations written to this rule
// cannot each hold a lock the other waits for. The order is the migration's own claim about
// itself, and this holds the file to it.
func TestTheSearchTermQueueTriggersLockTheirTablesInOneOrder(t *testing.T) {
	t.Parallel()
	sql, err := migrationFiles.ReadFile("migrations/20261101182522_search_term_queue_triggers.up.sql")
	if err != nil {
		t.Fatalf("read 20261101182522: %v", err)
	}
	text := string(sql)
	placed := -1
	for _, trigger := range []string{
		"asks_search_term_queue",
		"comments_search_term_queue",
		"issues_search_term_queue",
		"messages_search_term_queue",
		"document_search_term_queue",
	} {
		at := strings.Index(text, "create trigger "+trigger+" ")
		if at < 0 {
			t.Fatalf("20261101182522 creates no trigger %s", trigger)
		}
		if at < placed {
			t.Fatalf("20261101182522 creates its trigger %s at %d, before the one above it at %d", trigger, at, placed)
		}
		placed = at
	}
}
