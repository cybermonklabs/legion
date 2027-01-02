package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// copyNewTable is the rule of a table that a later migration brings. Texts are its text and JSON columns, which
// no scrub reads: one that can hold a person's words is in a table that the copy leaves empty (copyRuleOmit).
type copyNewTable struct {
	Rule  copyTableRule
	Texts []string
}

// copyNewTables are tables that no scrub has seen. They stand apart from copyRules, whose text every scrubbed
// copy records (copyScrubSources): a rule added there would refuse each copy that was scrubbed before. A rule
// here is in no such record, so refuseNewTables lets no scrub read one of these tables. A table moves to
// copyRules before a dump that holds it is copied.
var copyNewTables = map[string]copyNewTable{
	"document_scope_questions": {
		Rule: copyTableRule{
			Table: copyRuleOmit,
			Why: "the ask that each question of a document led to when the server's worker last indexed the comments of its scope, by block id and ask id " +
				"(migration 20261231114028); the copy leaves it empty, since the worker indexes the scope of a document without a row whole once and then writes the row",
		},
		Texts: []string{"questions"},
	},
	"search_items_unwritten": {
		Rule: copyTableRule{
			Table: copyRuleOmit,
			Why: "the kind and the id of each row of search_items whose text a BM25 index can still hold in its memory (migration 20261230080000), which " +
				"triggers on search_items note and a server's compaction clears; the copy empties search_items, writes its rows again and then builds each index from them, so no index holds one in its memory",
		},
		Texts: []string{"kind", "id"},
	},
	"search_word_changes": {
		Rule: copyTableRule{
			Table: copyRuleOmit,
			Why: "what each statement on search_items changed in search_word_counts, with the words, until the server's pass adds it there and deletes the row " +
				"(migration 20270102060000, which makes the table empty); the copy writes the counts of its rows into search_word_counts itself (copy_search_items.go)",
		},
		Texts: []string{"project_key", "words"},
	},
}

func init() {
	if err := addNewTables(copyRules, copyNewTables); err != nil {
		panic(err)
	}
}

func addNewTables(rules map[string]copyTableRule, added map[string]copyNewTable) error {
	for _, table := range slices.Sorted(maps.Keys(added)) {
		if _, ruled := rules[table]; ruled {
			return fmt.Errorf("the table %s has a rule in copyRules and one in copyNewTables: delete the one in copyNewTables", table)
		}
		rules[table] = added[table].Rule
	}
	return nil
}

// newTableFailures names each text column of a table of copyNewTables that its entry does not name.
func newTableFailures(table string, columns []schemaColumn) []string {
	added, ok := copyNewTables[table]
	if !ok {
		return nil
	}
	var failures []string
	for _, c := range columns {
		if isTextBearingType(c.DataType, c.UDTName) && !slices.Contains(added.Texts, c.Name) {
			failures = append(failures, fmt.Sprintf("new table %q text column %q (%s/%s) is not named in copyNewTables: no scrub reads this table", table, c.Name, c.DataType, c.UDTName))
		}
	}
	return failures
}

// refuseNewTables refuses to begin a copy of a source that holds a table of copyNewTables. A copy that has its
// census passed here before its scrub, so the table came with a later migration and holds no row of the source.
//
// Made-up rows pass: those of a seed, by the record of the restore that loaded it, and those of a test, whose
// target alone gives the copy an open store. A database without such a record can be a production dump that was
// loaded by hand, and copySource calls that a seed too where the target is in the cluster.
func refuseNewTables(ctx context.Context, pool *store.Pool, target copyTarget) error {
	if target.existingStore() != nil {
		return nil
	}
	if src, restored, err := readRestoreSource(ctx, pool); err != nil || restored && src.Kind == copySourceSeed {
		return err
	}
	censuses, err := heldCensuses(ctx, pool)
	if err != nil || len(censuses) > 0 {
		return err
	}
	var held []string
	if err := pool.QueryRow(ctx, `select coalesce(array_agg(name order by name), '{}') from unnest($1::text[]) name where to_regclass('public.' || quote_ident(name)) is not null`,
		slices.Sorted(maps.Keys(copyNewTables))).Scan(&held); err != nil {
		return fmt.Errorf("read whether the source holds a table that no scrub has seen: %w", err)
	}
	if len(held) == 0 {
		return nil
	}
	return fmt.Errorf("no scrub of this program has a rule for these tables of the source: %s. If the source is a seed, load the seed with loadgen restore. If it is production's data, move the tables' entries from copyNewTables to copyRules, which asks for a new scrub of every copy, and copy the source then", strings.Join(held, ", "))
}
