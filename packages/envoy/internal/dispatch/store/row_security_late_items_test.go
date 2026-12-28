package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type storedStatement struct {
	sql  string
	args []any
}

// storeInOrder commits after every perTransaction statements.
func storeInOrder(t *testing.T, database *Store, perTransaction int, statements ...storedStatement) {
	t.Helper()
	for batch := range slices.Chunk(statements, perTransaction) {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			for _, statement := range batch {
				if _, err := tx.Exec(t.Context(), statement.sql, statement.args...); err != nil {
					return fmt.Errorf("%s: %w", statement.sql, err)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// copiedItems holds an insert of each item whose insert gives its keys to the copies of its words.
var copiedItems = map[string]struct{ table, insert string }{
	"ask":     {"asks", `insert into asks (id, issue_key, author, question) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'a word')`},
	"comment": {"comments", `insert into comments (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'a word')`},
	"document": {"artifacts", `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'SEEDA', gen_random_uuid()::text, 'A document', 'doc', '{"kind":"user","id":"carol"}')`},
	"message": {"messages", `insert into messages (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'a word')`},
}

// wholeTextKinds are the kinds of a row of embeddings that holds the whole text of an item. The check of the table still
// admits them. No server writes one and no search reads one since the windows came, so none has an edge to its item.
var wholeTextKinds = []string{"ask", "comment", "document", "message"}

// TestACopyTakesTheKeysOfAnItemThatComesAfterIt stores a copy and then its item, in one transaction and in two. The copy
// loses the marker and keeps no trace of it. The control takes the step out of the item's insert: the comparison of the
// stored keys then names the copy beside its item, and one pass of the key fill repairs it.
func TestACopyTakesTheKeysOfAnItemThatComesAfterIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	tables := slices.Sorted(maps.Keys(itemCopies))
	kinds := kindsOfTables(t, database, tables)
	stored := 0
	eachCopy := func(perTransaction int, check func(table, kind, item string)) {
		t.Helper()
		reached := map[string]bool{}
		for _, table := range tables {
			for _, kind := range kinds[table] {
				post, _, _ := strings.Cut(kind, "_")
				item, passes := copiedItems[post]
				// A version names its project itself, and one of a message without a project stays closed to everybody.
				if !passes || table == "search_text_versions" && kind == "message" || table == "embeddings" && slices.Contains(wholeTextKinds, kind) {
					continue
				}
				stored++
				reached[post] = true
				id := fmt.Sprintf("7b000000-0000-4000-8000-%012d", stored)
				storeInOrder(t, database, perTransaction,
					storedStatement{itemCopies[table].insert, []any{kind, itemOfKind(kind, id)}}, storedStatement{item.insert, []any{id}})
				check(table, kind, itemOfKind(kind, id))
			}
		}
		if len(reached) != len(copiedItems) {
			t.Fatalf("the copies are of %v, want one of each item in copiedItems", slices.Sorted(maps.Keys(reached)))
		}
	}
	one := func(table string) string {
		return ` from ` + table + ` t where kind = $1 and ` + itemCopies[table].item + ` = $2`
	}

	for _, perTransaction := range []int{2, 1} {
		eachCopy(perTransaction, func(table, kind, item string) {
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t)`+one(table), kind, item),
				`{"`+RowSecurityClasses[table].KeyColumn()+`":"SEEDA","target_project_keys":[],"copied_project_keys":[]}`)
		})
	}
	requireRowSecurityExpectedKeys(t, database, tables)

	for _, item := range copiedItems {
		changeRow(t, database, WithoutInsertStepForTest(item.table))
	}
	eachCopy(1, func(table, kind, item string) {
		var marked, differs bool
		if err := database.Pool.QueryRow(t.Context(), `select target_project_keys = array[$3], `+
			rowSecurityExpectedKeyDifferenceSQL(rowSecurityMetadataOf(t, table))+one(table), kind, item, NobodyTarget).Scan(&marked, &differs); err != nil {
			t.Fatal(err)
		}
		if !marked || !differs {
			t.Errorf("control: without the step the copy of %s in %s has the marker: %t, and is named: %t; want both", kind, table, marked, differs)
		}
	})
	for _, table := range tables {
		statement, err := RowSecurityClasses.fillStatement(table)
		if err != nil {
			t.Fatal(err)
		}
		if repaired := markerCopyPass(t, database, statement); repaired == 0 {
			t.Errorf("a pass of the key fill over %s repaired no copy", table)
		}
	}
	requireRowSecurityExpectedKeys(t, database, tables)
}

// TestNoProjectAndNoViewerNamesAMarker: a viewer whose list held a marker would read the rows that it closes.
func TestNoProjectAndNoViewerNamesAMarker(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, marker := range reservedTargets {
		if _, err := Prepare(Viewer{Sees: []string{"SEEDA", marker}}); err == nil || !strings.Contains(err.Error(), "marks a row") {
			t.Errorf("a viewer that names %q: %v, want a refusal", marker, err)
		}
		if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ($1, 'A marker', 'carol')`, marker); err == nil || !strings.Contains(err.Error(), "projects_key_check") {
			t.Errorf("a project with the key %q: %v, want a refusal by projects_key_check", marker, err)
		}
	}
}
