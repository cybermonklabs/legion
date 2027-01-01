package store

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const unreadKeyColumnCensus = `
with eligible_tables as materialized (
  select c.oid, c.relname, has_table_privilege('dispatch_reader', c.oid, 'SELECT') as read_all
    from pg_class c join pg_namespace n on n.oid = c.relnamespace` + readerColumnTableFilter + `
)
select count(*), coalesce(array_agg(c.relname || '.' || a.attname) filter (where
  case when c.read_all or c.relname = 'pull_request_heads' then false else not has_column_privilege('dispatch_reader', c.oid, a.attnum, 'SELECT') end
), '{}'::text[])
  from eligible_tables c` + readerColumnAttributes

func readUnreadKeyColumns(t *testing.T, q readerQuerier) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), unreadKeyColumnCensus)
	if err != nil {
		t.Fatal(err)
	}
	type census struct {
		Count  int64
		Unread []string
	}
	result, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[census])
	if err != nil {
		t.Fatal(err)
	}
	if result.Count == 0 {
		t.Fatal("reader census found no Dispatch columns")
	}
	unread := slices.DeleteFunc(result.Unread, func(name string) bool {
		return slices.Contains(dispatchReaderNeverRead, name)
	})
	slices.Sort(unread)
	return unread
}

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
	var compared int
	readAndCompare := func(q readerQuerier) []string {
		t.Helper()
		got := readUnreadKeyColumns(t, q)
		want := unreadColumns(readColumnCensus(t, q))
		if !slices.Equal(got, want) {
			t.Errorf("unread census differs from the original query at read %d: got %v, want %v", compared+1, got, want)
		}
		compared++
		return got
	}
	before := readAndCompare(st.Pool)
	withheld := func(q readerQuerier) (unread, fresh []string) {
		unread = readAndCompare(q)
		return unread, slices.DeleteFunc(slices.Clone(unread), func(column string) bool { return slices.Contains(before, column) })
	}
	controlled := false
	for _, migration := range migrations {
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
			unread, _ := withheld(tx)
			if len(unread) <= len(partly) {
				t.Errorf("control: %s without its grant withholds no column from dispatch_reader", control)
			}
			if want := unreadColumns(readColumnCensus(t, tx)); !slices.Equal(unread, want) {
				t.Errorf("control: unread columns %v, want %v", unread, want)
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
		unread, fresh := withheld(st.Pool)
		if len(fresh) != 0 && slices.Contains(named, migration.Name) {
			t.Errorf("%s adds %v and gives dispatch_reader no right to read them", migration.Name, fresh)
		}
		before = unread
	}
	if compared != len(migrations)+3 {
		t.Errorf("compared %d censuses, want %d", compared, len(migrations)+3)
	}
	t.Logf("column-rights comparison: migrations=%d censuses=%d", len(migrations), compared)
	if !controlled {
		t.Errorf("no migration is named %s, so the control did not run", control)
	}
}
