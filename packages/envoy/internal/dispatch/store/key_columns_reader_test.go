//go:build testhooks

package store

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestAKeyColumnComesWithTheReadRolesRight: a column whose grant stands in a later file takes its whole table away from
// dispatch_reader's select * in between, and for good where a release stops there. The control is a file without its grant,
// for a table of which the role cannot read every column. The census of every column runs after each file, named or not: it
// gives the next file its before, and it fails where dispatch_reader or every Dispatch column is gone.
func TestAKeyColumnComesWithTheReadRolesRight(t *testing.T) {
	t.Parallel()
	const control = "20270101081501_task_bound_pull_base_refresh.up.sql"
	list, err := os.ReadFile("testdata/lock_form_migrations.txt")
	if err != nil {
		t.Fatal(err)
	}
	named := readBusyTables(string(list))
	migrations := slices.DeleteFunc(slices.Clone(shippedMigrations(t)), func(m pgmigrate.Migration) bool { return m.Baseline != nil || m.Name < slices.Min(named) })
	st := openMigratedTestStore(t, migrationBefore(t, migrations[0].Version))
	before := readUnreadColumns(t, st.Pool, "the migrations before "+migrations[0].Name)
	var scripts, reads int
	var migrationWall, censusWall, migrationAcquire, censusAcquire time.Duration
	var migrationOpens, censusOpens int64
	controlled := false
	for _, migration := range migrations {
		if migration.Name == control {
			controlled = true
			ungranted, _, _ := strings.Cut(migration.SQL, "do $$")
			tx := readerTx(t, st)
			readerSQL(t, tx, "revoke select (commit_keys) on pull_request_heads from dispatch_reader")
			partly := readUnreadColumns(t, tx, "the control's revoke")
			if !slices.Contains(partly, "pull_request_heads.commit_keys") {
				t.Error("control: dispatch_reader still reads every column of pull_request_heads")
			}
			readerSQL(t, tx, ungranted)
			if unread := readUnreadColumns(t, tx, control+" without its grant"); len(unread) <= len(partly) {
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
		beforeMigration := st.Pool.Stat()
		migrationStarted := time.Now()
		for index, statement := range statements {
			what := "apply " + migration.Name
			if index+1 < len(statements) {
				execScript(t, t.Context(), st, what, statement)
				continue
			}
			execScriptBeforeRightsRead(t, st, what, statement)
		}
		migrationWall += time.Since(migrationStarted)
		afterMigration := st.Pool.Stat()
		migrationOpens += afterMigration.NewConnsCount() - beforeMigration.NewConnsCount()
		migrationAcquire += afterMigration.AcquireDuration() - beforeMigration.AcquireDuration()
		scripts += len(statements)
		censusStarted := time.Now()
		unread := readUnreadColumns(t, st.Pool, migration.Name)
		censusWall += time.Since(censusStarted)
		afterCensus := st.Pool.Stat()
		censusOpens += afterCensus.NewConnsCount() - afterMigration.NewConnsCount()
		censusAcquire += afterCensus.AcquireDuration() - afterMigration.AcquireDuration()
		reads++
		fresh := slices.DeleteFunc(slices.Clone(unread), func(column string) bool { return slices.Contains(before, column) })
		if len(fresh) != 0 && slices.Contains(named, migration.Name) {
			t.Errorf("%s adds %v and gives dispatch_reader no right to read them", migration.Name, fresh)
		}
		before = unread
	}
	t.Logf("COLUMN_RIGHTS_CONNECTIONS migrations=%d scripts=%d censuses=%d migration-new=%d census-new=%d migration-wall=%s census-wall=%s migration-acquire=%s census-acquire=%s",
		len(migrations), scripts, reads, migrationOpens, censusOpens, migrationWall, censusWall, migrationAcquire, censusAcquire)
	if !controlled {
		t.Errorf("no migration is named %s, so the control did not run", control)
	}
}

func execScriptBeforeRightsRead(t *testing.T, st *Store, what, script string) {
	t.Helper()
	ctx := t.Context()
	conn, err := st.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if _, err := conn.Exec(ctx, script); err != nil {
		conn.Release()
		t.Fatalf("%s: %v", what, err)
	}
	ReleaseAsNew(ctx, conn)
}

const unreadColumnCensus = `
select count(*), coalesce(array_agg(name order by name) filter (where not readable), '{}')
  from (` + readerColumnCensus + `) census (name, readable)`

func readUnreadColumns(t *testing.T, q readerQuerier, after string) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), unreadColumnCensus)
	if err != nil {
		t.Fatalf("after %s, read the columns that dispatch_reader cannot read: %v", after, err)
	}
	type census struct {
		Columns int
		Unread  []string
	}
	found, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[census])
	if err != nil {
		t.Fatalf("after %s, read the columns that dispatch_reader cannot read: %v", after, err)
	}
	if found.Columns == 0 {
		t.Fatalf("after %s the census finds no Dispatch column", after)
	}
	return slices.DeleteFunc(found.Unread, func(name string) bool { return slices.Contains(dispatchReaderNeverRead, name) })
}
