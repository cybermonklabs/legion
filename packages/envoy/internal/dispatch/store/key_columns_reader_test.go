package store

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestAKeyColumnComesWithTheReadRolesRight: a column whose grant stands in a later file takes its whole table away from
// dispatch_reader's select * in between, and for good where a release stops there. The control is a file without its grant,
// for a table of which the role cannot read every column. The census of every column runs where a judgment reads it: after
// each named file, and after the file just before one, which gives that one its before. After each other file a cheap read
// asks only what the census would fail on: that dispatch_reader and a Dispatch column still stand.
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
	judged := func(i int) bool { return i < len(migrations) && slices.Contains(named, migrations[i].Name) }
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
		switch migration.Name {
		case "20261229080241_queue_trigger_owners.up.sql":
			execScript(t, t.Context(), st, "control", "revoke select (commit_keys) on public.pull_request_heads from dispatch_reader")
		case "20261229080300_role_holder_revision_keys.up.sql":
			execScript(t, t.Context(), st, "control", "revoke select (project_key) on public.issue_role_holder_revisions from dispatch_reader")
		case "20261229080307_check_result_supersession_keys.up.sql":
			execScript(t, t.Context(), st, "control", "revoke select (project_key) on public.check_result_supersessions from dispatch_reader")
		case "20261229080402_row_security_switch.up.sql":
			execScript(t, t.Context(), st, "control", "alter role dispatch_reader rename to dispatch_reader_control_gone")
			t.Cleanup(func() {
				_, _ = st.Pool.Exec(context.Background(), "alter role dispatch_reader_control_gone rename to dispatch_reader")
			})
		}
		if !judged(i) && !judged(i+1) {
			readerCatalogStands(t, st, migration.Name)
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

const readerCatalogStandsQuery = `
select to_regrole('dispatch_reader') is not null, exists (
  select from pg_class c join pg_namespace n on n.oid = c.relnamespace
    join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
   where n.nspname = 'public' and c.relkind in ('r', 'p', 'v', 'm', 'f') and not c.relispartition
     and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e'))`

func readerCatalogStands(t *testing.T, st *Store, after string) {
	t.Helper()
	var role, column bool
	if err := st.Pool.QueryRow(t.Context(), readerCatalogStandsQuery).Scan(&role, &column); err != nil {
		t.Fatalf("after %s, read whether dispatch_reader and a Dispatch column stand: %v", after, err)
	}
	if !role || !column {
		t.Fatalf("after %s the reader census cannot run: dispatch_reader stands %t, a Dispatch column stands %t", after, role, column)
	}
}
