package main

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// newTableDDL makes each table of copyNewTables as its migration does.
var newTableDDL = map[string]string{
	"document_scope_questions": `create table public.document_scope_questions (artifact_id uuid primary key references public.artifacts (id) on delete cascade, version integer not null, questions jsonb not null)`,
	"search_items_unwritten":   `create table public.search_items_unwritten (kind text not null, id text not null, written xid8 not null, primary key (kind, id))`,
}

// TestACopyOfASourceWithATableThatNoScrubHasSeenIsRefused gives a source each table of copyNewTables, and then
// begins copies of one that holds them all, by the scrub alone and up to a multiple, with the program's own
// migrations and without them. Each is refused by the table's name and writes nothing. A copy whose tables came
// after its census goes on.
func TestACopyOfASourceWithATableThatNoScrubHasSeenIsRefused(t *testing.T) {
	t.Parallel()
	c := copyCase{t, storetest.Open(t), copyOptions{CopyID: "new-table", PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}}
	if err := refuseNewTables(t.Context(), c.database.Pool); err != nil {
		t.Fatalf("a source without the table is refused: %v", err)
	}
	for _, table := range slices.Sorted(maps.Keys(copyNewTables)) {
		c.exec(newTableDDL[table])
		if err := refuseNewTables(t.Context(), c.database.Pool); err == nil || !strings.Contains(err.Error(), table) {
			t.Errorf("a source with the table %s: %v, want a refusal that names it", table, err)
		}
		c.exec(`drop table ` + table)
	}
	for _, ddl := range newTableDDL {
		c.exec(ddl)
	}
	c.exec(`insert into search_items_unwritten (kind, id, written) values ('issue', 'NEW-1', pg_current_xact_id())`)
	for _, image := range []bool{false, true} {
		c.opts.ImageMigrated = image
		for _, multiple := range []int{0, 1} {
			if _, err := c.run(multiple); err == nil || !strings.Contains(err.Error(), "search_items_unwritten") {
				t.Errorf("a copy with the multiple %d of a source with the table, image-migrated %t, ended with %v, want a refusal that names it", multiple, image, err)
			}
		}
	}
	if left := c.read(`select concat_ws(' ', to_regclass('public.loadtest_copy_progress'), (select count(*) from search_items_unwritten))`); left != "1" {
		t.Errorf("the refused copies left %q (the copy's records, the table's rows), want no record and the row", left)
	}

	c.exec(copyProgressDDL)
	c.mark(&copyRecord{CopyID: "new-table"})
	if err := refuseNewTables(t.Context(), c.database.Pool); err != nil {
		t.Errorf("a copy whose tables came after its census is refused: %v", err)
	}
}

// TestANewTableFitsItsRule reads the rules against a schema without the new tables, with them, and with a text
// column in each that its entry does not name.
func TestANewTableFitsItsRule(t *testing.T) {
	t.Parallel()
	c := copyCase{t, storetest.Open(t), copyOptions{}}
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
		t.Errorf("without the tables the rules fail: %v", failures)
	}
	for _, ddl := range newTableDDL {
		c.exec(ddl)
	}
	if failures := named(); len(failures) > 0 {
		t.Errorf("with the tables the rules fail: %v", failures)
	}
	for _, table := range slices.Sorted(maps.Keys(copyNewTables)) {
		c.exec(`alter table ` + table + ` add column words text`)
		if failures := named(); len(failures) != 1 || !strings.Contains(failures[0], table) || !strings.Contains(failures[0], `"words"`) {
			t.Errorf("with a text column of %s that its entry does not name the rules fail with %v, want one failure that names the column", table, failures)
		}
		c.exec(`alter table ` + table + ` drop column words`)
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
