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

var copiedItems = map[string]struct{ table, insert string }{
	"ask":     {"asks", `insert into asks (id, issue_key, author, question) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'a word')`},
	"comment": {"comments", `insert into comments (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'a word')`},
	"document": {"artifacts", `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'SEEDA', gen_random_uuid()::text, 'A document', 'doc', '{"kind":"user","id":"carol"}')`},
	"message": {"messages", `insert into messages (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'a word')`},
}

var wholeTextKinds = []string{"ask", "comment", "document", "message"}

// TestACopyThatComesBeforeItsItemStaysClosedOrTakesItsKeys stores a copy and then its item, in one transaction and in two,
// an order that no server writes. The insert of a question passes its keys on to the copy, which loses the marker and keeps
// no trace of it. The insert of a document, a comment or a message passes nothing on: no reader sees the copy, the
// comparison of the stored keys names it beside its item, and one pass of the key fill repairs it. The control takes the
// step out of the question's insert, and its copies then stay closed too.
func TestACopyThatComesBeforeItsItemStaysClosedOrTakesItsKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	tables := slices.Sorted(maps.Keys(itemCopies))
	kinds := kindsOfTables(t, database, tables)
	stored := 0
	eachCopy := func(perTransaction int, check func(table, kind, item, source string)) {
		t.Helper()
		reached := map[string]bool{}
		for _, table := range tables {
			for _, kind := range kinds[table] {
				post, _, _ := strings.Cut(kind, "_")
				item, passes := copiedItems[post]
				if !passes || table == "search_text_versions" && kind == "message" || table == "embeddings" && slices.Contains(wholeTextKinds, kind) {
					continue
				}
				stored++
				reached[post] = true
				id := fmt.Sprintf("7b000000-0000-4000-8000-%012d", stored)
				storeInOrder(t, database, perTransaction,
					storedStatement{itemCopies[table].insert, []any{kind, itemOfKind(kind, id)}}, storedStatement{item.insert, []any{id}})
				check(table, kind, itemOfKind(kind, id), item.table)
			}
		}
		if len(reached) != len(copiedItems) {
			t.Fatalf("the copies are of %v, want one of each item in copiedItems", slices.Sorted(maps.Keys(reached)))
		}
	}
	one := func(table string) string {
		return ` from ` + table + ` t where kind = $1 and ` + itemCopies[table].item + ` = $2`
	}
	staysClosed := func(table, kind, item, _ string) {
		t.Helper()
		var marked, differs bool
		if err := database.Pool.QueryRow(t.Context(), `select target_project_keys = array[$3], `+
			rowSecurityExpectedKeyDifferenceSQL(rowSecurityMetadataOf(t, table))+one(table), kind, item, NobodyTarget).Scan(&marked, &differs); err != nil {
			t.Fatal(err)
		}
		if !marked || !differs {
			t.Errorf("the copy of %s in %s has the marker: %t, and is named: %t; want both", kind, table, marked, differs)
		}
	}
	repair := func() {
		t.Helper()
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

	taken := map[string]bool{}
	for _, perTransaction := range []int{2, 1} {
		eachCopy(perTransaction, func(table, kind, item, source string) {
			if RowSecurityClasses[source].NarrowInsert {
				staysClosed(table, kind, item, source)
				return
			}
			taken[source] = true
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t)`+one(table), kind, item),
				`{"`+RowSecurityClasses[table].KeyColumn()+`":"SEEDA","target_project_keys":[],"copied_project_keys":[]}`)
		})
	}
	if got := slices.Sorted(maps.Keys(taken)); !slices.Equal(got, []string{"asks"}) {
		t.Errorf("the inserts of %v pass their keys on to a copy, want those of asks alone", got)
	}
	repair()

	changeRow(t, database, WithoutInsertStepForTest("asks"))
	eachCopy(1, staysClosed)
	repair()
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
