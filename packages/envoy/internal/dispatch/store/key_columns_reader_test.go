package store

import (
	"cmp"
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
	timingStart := time.Now()
	type timedStep struct {
		name string
		took time.Duration
	}
	var applies, censuses []timedStep
	var applyTotal, censusTotal, controlTotal time.Duration
	const control = "20261229080024_repository_columns_pull_request_heads.up.sql"
	list, err := os.ReadFile("testdata/lock_form_migrations.txt")
	if err != nil {
		t.Fatal(err)
	}
	named := readBusyTables(string(list))
	migrations := slices.DeleteFunc(slices.Clone(shippedMigrations(t)), func(m pgmigrate.Migration) bool { return m.Baseline != nil || m.Name < slices.Min(named) })
	t.Logf("TIMING load: %v, %d migrations, %d named", time.Since(timingStart), len(migrations), len(named))
	openStart := time.Now()
	st := openMigratedTestStore(t, migrationBefore(t, migrations[0].Version))
	t.Logf("TIMING open template copy at %d: %v", migrationBefore(t, migrations[0].Version), time.Since(openStart))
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
			controlStart := time.Now()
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
			controlTotal = time.Since(controlStart)
		}
		statements := []string{migration.SQL}
		if migration.NonTransactional {
			statements = pgmigrate.Statements(migration.SQL)
		}
		applyStart := time.Now()
		for _, statement := range statements {
			execScript(t, t.Context(), st, "apply "+migration.Name, statement)
		}
		applyTook := time.Since(applyStart)
		applyTotal += applyTook
		applies = append(applies, timedStep{migration.Name, applyTook})
		// CONTROL, reverted in the next commit: 080300 (the first of its run) and 080307 (inside a run) each add a key
		// column that comes without dispatch_reader's right; 080241, not named, takes one away before 080300, which the
		// census must not blame on 080300.
		switch migration.Name {
		case "20261229080241_queue_trigger_owners.up.sql":
			execScript(t, t.Context(), st, "control", "revoke select (commit_keys) on public.pull_request_heads from dispatch_reader")
		case "20261229080300_role_holder_revision_keys.up.sql":
			execScript(t, t.Context(), st, "control", "revoke select (project_key) on public.issue_role_holder_revisions from dispatch_reader")
		case "20261229080307_check_result_supersession_keys.up.sql":
			execScript(t, t.Context(), st, "control", "revoke select (project_key) on public.check_result_supersessions from dispatch_reader")
		}
		if !judged(i) && !judged(i+1) {
			continue
		}
		censusStart := time.Now()
		unread, fresh := withheld(st.Pool)
		censusTook := time.Since(censusStart)
		censusTotal += censusTook
		censuses = append(censuses, timedStep{migration.Name, censusTook})
		if len(fresh) != 0 && judged(i) {
			t.Errorf("%s adds %v and gives dispatch_reader no right to read them", migration.Name, fresh)
		}
		before = unread
	}
	if !controlled {
		t.Errorf("no migration is named %s, so the control did not run", control)
	}
	byTime := func(a, b timedStep) int { return cmp.Compare(b.took, a.took) }
	slices.SortFunc(applies, byTime)
	slices.SortFunc(censuses, byTime)
	var columns int
	if err := st.Pool.QueryRow(t.Context(), "select count(*) from ("+readerColumnCensus+") c").Scan(&columns); err != nil {
		t.Fatal(err)
	}
	t.Logf("TIMING total %v: apply %v over %d, census %v over %d (%d columns at the end), control %v", time.Since(timingStart), applyTotal, len(applies), censusTotal, len(censuses), columns, controlTotal)
	for _, step := range applies[:min(15, len(applies))] {
		t.Logf("TIMING slowest apply %v %s", step.took, step.name)
	}
	for _, step := range censuses[:min(5, len(censuses))] {
		t.Logf("TIMING slowest census %v %s", step.took, step.name)
	}
}
