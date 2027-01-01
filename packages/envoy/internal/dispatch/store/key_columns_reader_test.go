package store

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestAKeyColumnComesWithTheReadRolesRight: a column whose grant stands in a later file takes its whole table away from
// dispatch_reader's select * in between, and for good where a release stops there. The control is a file without its grant,
// for a table of which the role cannot read every column.
func TestAKeyColumnComesWithTheReadRolesRight(t *testing.T) {
	t.Parallel()
	started := time.Now()
	const control = "20261229080024_repository_columns_pull_request_heads.up.sql"
	list, err := os.ReadFile("testdata/lock_form_migrations.txt")
	if err != nil {
		t.Fatal(err)
	}
	named := readBusyTables(string(list))
	migrations := slices.DeleteFunc(slices.Clone(shippedMigrations(t)), func(m pgmigrate.Migration) bool { return m.Baseline != nil || m.Name < slices.Min(named) })
	enumerationTime := time.Since(started)
	prefixStarted := time.Now()
	st := openMigratedTestStore(t, migrationBefore(t, migrations[0].Version))
	prefixTime := time.Since(prefixStarted)
	var rightsTime, unreadTime, diffTime, applyTime, controlTime time.Duration
	var rightsReads, applied, scripts int
	var slowestMigration string
	var slowestTime time.Duration
	readUnread := func(q readerQuerier) []string {
		readStarted := time.Now()
		columns := readColumnCensus(t, q)
		rightsTime += time.Since(readStarted)
		rightsReads++
		convertStarted := time.Now()
		unread := unreadColumns(columns)
		unreadTime += time.Since(convertStarted)
		return unread
	}
	before := readUnread(st.Pool)
	withheld := func(q readerQuerier) (unread, fresh []string) {
		unread = readUnread(q)
		diffStarted := time.Now()
		fresh = slices.DeleteFunc(slices.Clone(unread), func(column string) bool { return slices.Contains(before, column) })
		diffTime += time.Since(diffStarted)
		return unread, fresh
	}
	controlled := false
	for _, migration := range migrations {
		if migration.Name == control {
			controlStarted := time.Now()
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
			controlTime += time.Since(controlStarted)
		}
		applyStarted := time.Now()
		statements := []string{migration.SQL}
		if migration.NonTransactional {
			statements = pgmigrate.Statements(migration.SQL)
		}
		for _, statement := range statements {
			execScript(t, t.Context(), st, "apply "+migration.Name, statement)
		}
		elapsed := time.Since(applyStarted)
		applyTime += elapsed
		if elapsed > slowestTime {
			slowestMigration, slowestTime = migration.Name, elapsed
		}
		applied++
		scripts += len(statements)
		unread, fresh := withheld(st.Pool)
		if len(fresh) != 0 && slices.Contains(named, migration.Name) {
			t.Errorf("%s adds %v and gives dispatch_reader no right to read them", migration.Name, fresh)
		}
		before = unread
	}
	t.Logf("key-column rights phases: migrations=%d scripts=%d catalog-reads=%d enumeration=%s prefix=%s apply=%s rights-read=%s unread=%s diff=%s control-total=%s whole=%s slowest-migration=%s slowest-apply=%s",
		applied, scripts, rightsReads, enumerationTime, prefixTime, applyTime, rightsTime, unreadTime, diffTime, controlTime, time.Since(started), slowestMigration, slowestTime)
	if !controlled {
		t.Errorf("no migration is named %s, so the control did not run", control)
	}
}
