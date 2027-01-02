package main

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// loadedCopyTarget is a test's database as a target of the program holds it, which the copy opens by its DSN.
type loadedCopyTarget struct {
	storeTestCopyTarget
	dsn string
}

func (t loadedCopyTarget) targetDSN() string           { return t.dsn }
func (t loadedCopyTarget) existingStore() *store.Store { return nil }

// TestACopyOfASourceWithATableThatNoScrubHasSeenIsRefused takes the tables of copyNewTables from a source, which
// the server's migrations gave it, and gives each back alone. Then it begins copies of a source that holds them
// all and that no restore recorded, as a dump loaded by hand, by the scrub alone and up to a multiple, with the
// program's own migrations and without them. Each is refused by the tables' names and writes nothing. The
// source is refused as a recorded dump too, and passes as a recorded seed. A copy of the dump whose tables came
// after its census goes on.
func TestACopyOfASourceWithATableThatNoScrubHasSeenIsRefused(t *testing.T) {
	t.Parallel()
	c := copyCase{t, storetest.Open(t), copyOptions{CopyID: "new-table"}}
	openWordChanges(t, c.database)
	now := time.Now().UTC()
	target := loadedCopyTarget{storeTestCopyTarget{database: c.database}, c.database.Pool.Config().ConnString()}
	refused := func() error { return refuseNewTables(t.Context(), c.database.Pool, target) }
	take := func(table string) { c.exec(`alter table ` + table + ` rename to taken_` + table) }
	giveBack := func(table string) { c.exec(`alter table taken_` + table + ` rename to ` + table) }
	for table := range copyNewTables {
		take(table)
	}
	if err := refused(); err != nil {
		t.Fatalf("a source without the tables is refused: %v", err)
	}
	for _, table := range slices.Sorted(maps.Keys(copyNewTables)) {
		giveBack(table)
		if err := refused(); err == nil || !strings.Contains(err.Error(), table) {
			t.Errorf("a source with the table %s: %v, want a refusal that names it", table, err)
		}
		take(table)
	}
	for table := range copyNewTables {
		giveBack(table)
	}
	c.exec(`insert into search_items_unwritten (kind, id, written) values ('issue', 'NEW-1', pg_current_xact_id())`)
	for _, image := range []bool{false, true} {
		for _, multiple := range []int{0, 1} {
			_, err := copyDatabase(t.Context(), target, copyOptions{
				CopyID: c.opts.CopyID, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: now,
				ImageMigrated: image, ScrubOnly: multiple == 0, Multiple: multiple,
			})
			if err == nil || !strings.Contains(err.Error(), "document_scope_questions, search_items_unwritten, search_word_changes") || !strings.Contains(err.Error(), "load the seed with loadgen restore") {
				t.Errorf("a copy with the multiple %d of a source with the tables, image-migrated %t, ended with %v, want a refusal that names them and the way for a seed", multiple, image, err)
			}
		}
	}
	if left := c.read(`select concat_ws(' ', to_regclass('public.loadtest_copy_progress'), (select count(*) from search_items_unwritten))`); left != "1" {
		t.Errorf("the refused copies left %q (the copy's records, the table's rows), want no record and the row", left)
	}

	record := func(kind string) {
		t.Helper()
		if err := writeRestoreSource(t.Context(), c.database.Pool, copySource{Kind: kind, SnapshotTime: now, BuildStartedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	record(copySourceSeed)
	if err := refused(); err != nil {
		t.Errorf("a seed that a restore loaded is refused: %v", err)
	}
	record(copySourceDump)
	if err := refused(); err == nil {
		t.Error("a dump that a restore loaded is not refused")
	}
	c.exec(copyProgressDDL)
	c.mark(&copyRecord{CopyID: c.opts.CopyID})
	if err := refused(); err != nil {
		t.Errorf("a copy whose tables came after its census is refused: %v", err)
	}
}

// TestTheScrubOfASeedEmptiesTheTablesThatNoScrubHasSeen scrubs a seed with rows in each table of copyNewTables,
// opened as the program opens it, so that only the restore's record lets it pass. The databases of other tests
// on the server can end the copy with an error once the scrub is done.
func TestTheScrubOfASeedEmptiesTheTablesThatNoScrubHasSeen(t *testing.T) {
	t.Parallel()
	c := copyCase{t, storetest.Open(t), copyOptions{CopyID: "new-table-seed"}}
	openWordChanges(t, c.database)
	writeSmallCopySource(t, c.database, "NEW", 1)
	c.exec(`insert into document_scope_questions (artifact_id, version, questions) select id, 1, '{"b1": "a question"}' from artifacts order by id limit 1`)
	c.exec(`insert into search_word_changes (project_key, items, removed, words, changes) values ('NEW', 1, 0, '{"word"}', '{1}')`)
	const rows = `select concat_ws(' ', (select count(*) from document_scope_questions), (select count(*) from search_items_unwritten), (select count(*) from search_word_changes))`
	if held := strings.Fields(c.read(rows)); slices.Contains(held, "0") {
		t.Fatalf("premise: the seed's new tables hold %v rows, want some in each", held)
	}
	now := time.Now().UTC()
	if err := writeRestoreSource(t.Context(), c.database.Pool, copySource{Kind: copySourceSeed, SnapshotTime: now, BuildStartedAt: now}); err != nil {
		t.Fatal(err)
	}
	target := loadedCopyTarget{storeTestCopyTarget{database: c.database}, c.database.Pool.Config().ConnString()}
	_, err := copyDatabase(t.Context(), target, copyOptions{
		CopyID: c.opts.CopyID, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: now, ScrubOnly: true,
	})
	if err != nil && !strings.Contains(err.Error(), "the scrub is done") {
		t.Fatal(err)
	}
	if held := c.read(rows); held != "0 0 0" {
		t.Errorf("after the scrub the seed's new tables hold %s rows, want none", held)
	}
}

// TestANewTableFitsItsRule reads the rules against a schema with the new tables, as the server's migrations make
// them, with a text column in each that its entry does not name, and without the tables.
func TestANewTableFitsItsRule(t *testing.T) {
	t.Parallel()
	c := copyCase{t, storetest.Open(t), copyOptions{}}
	openWordChanges(t, c.database)
	named := func() []string {
		t.Helper()
		failures, err := copyCatalogRuleFailures(t.Context(), c.database.Pool, true)
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(failures, func(failure string) bool {
			return !slices.ContainsFunc(slices.Collect(maps.Keys(copyNewTables)), func(table string) bool { return strings.Contains(failure, table) })
		})
	}
	if failures := named(); len(failures) > 0 {
		t.Errorf("with the tables the rules fail: %v", failures)
	}
	for _, table := range slices.Sorted(maps.Keys(copyNewTables)) {
		c.exec(`alter table ` + table + ` add column prose text`)
		if failures := named(); len(failures) != 1 || !strings.Contains(failures[0], table) || !strings.Contains(failures[0], `"prose"`) {
			t.Errorf("with a text column of %s that its entry does not name the rules fail with %v, want one failure that names the column", table, failures)
		}
		c.exec(`alter table ` + table + ` drop column prose`)
	}
	for table := range copyNewTables {
		c.exec(`drop table ` + table)
	}
	if failures := named(); len(failures) > 0 {
		t.Errorf("without the tables the rules fail: %v", failures)
	}
}

func TestATableWithTwoRulesIsRefused(t *testing.T) {
	t.Parallel()
	added := map[string]copyNewTable{"issues": {}}
	if err := addNewTables(map[string]copyTableRule{"issues": {}}, added); err == nil || !strings.Contains(err.Error(), "issues") {
		t.Errorf("a table with two rules: %v, want an error that names it", err)
	}
	rules := map[string]copyTableRule{}
	if err := addNewTables(rules, added); err != nil || len(rules) != 1 {
		t.Errorf("a table with one rule: %v and %d rules, want one", err, len(rules))
	}
}
