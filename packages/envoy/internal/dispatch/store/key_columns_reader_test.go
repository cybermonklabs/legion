package store

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestAKeyColumnComesWithTheReadRolesRight: a column whose grant stands in a later file takes its whole table away from
// dispatch_reader's select * in between, and for good where a release stops there. The control is a file without its grant,
// for a table of which the role cannot read every column.
func TestAKeyColumnComesWithTheReadRolesRight(t *testing.T) {
	t.Parallel()
	const control = "20261229080024_repository_columns_pull_request_heads.up.sql"
	list, err := os.ReadFile("testdata/lock_form_migrations.txt")
	if err != nil {
		t.Fatal(err)
	}
	named := readBusyTables(string(list))
	migrations := slices.DeleteFunc(slices.Clone(shippedMigrations(t)), func(m pgmigrate.Migration) bool { return m.Baseline != nil || m.Name < slices.Min(named) })
	st := openMigratedTestStore(t, migrationBefore(t, migrations[0].Version))
	// The census reads every column of every table, so the walk takes it only where a judgment reads it: after each
	// named migration, whose new unread columns it finds, and after the migration just before one, which gives that
	// one its before. No census past the last named migration is judged, so the walk ends there.
	judged := func(i int) bool { return i < len(migrations) && slices.Contains(named, migrations[i].Name) }
	for len(migrations) > 0 && !judged(len(migrations)-1) {
		migrations = migrations[:len(migrations)-1]
	}
	before := unreadColumns(readColumnCensus(t, st.Pool))
	withheld := func(q readerQuerier) (unread, fresh []string) {
		unread = unreadColumns(readColumnCensus(t, q))
		return unread, slices.DeleteFunc(slices.Clone(unread), func(column string) bool { return slices.Contains(before, column) })
	}
	controlled := false
	for i, migration := range migrations {
		if migration.Name == control {
			controlled = true
			ungranted, _, _ := strings.Cut(migration.SQL, "do $$")
			tx := readerTx(t, st)
			readerSQL(t, tx, "revoke select (commit_keys) on pull_request_heads from dispatch_reader")
			partly, _ := withheld(tx)
			if !slices.Contains(partly, "pull_request_heads.commit_keys") {
				t.Error("control: dispatch_reader still reads every column of pull_request_heads")
			}
			readerSQL(t, tx, ungranted)
			if unread, _ := withheld(tx); len(unread) <= len(partly) {
				t.Errorf("control: %s without its grant withholds no column from dispatch_reader", control)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		statements := []string{migration.SQL}
		if migration.NonTransactional {
			statements = pgmigrate.Statements(migration.SQL)
		}
		for _, statement := range statements {
			execScript(t, t.Context(), st, "apply "+migration.Name, statement)
		}
		if !judged(i) && !judged(i+1) {
			continue
		}
		unread, fresh := withheld(st.Pool)
		if len(fresh) != 0 && judged(i) {
			t.Errorf("%s adds %v and gives dispatch_reader no right to read them", migration.Name, fresh)
		}
		before = unread
	}
	if !controlled {
		t.Errorf("no migration is named %s, so the control did not run", control)
	}
}
