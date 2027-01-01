//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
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
//
// The text of a message in search_text_versions is left out, because the key fill does not repair it. Such a text names a
// project itself. Before its message it takes that one and no marker, so it counts as complete without the other projects
// of the message. Only a restore stores it in that order, and running-dispatch.md says how to write it again.
func TestACopyThatComesBeforeItsItemStaysClosedOrTakesItsKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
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

// TestALostCopyStaysClosedWhateverElseItNames holds the order of the targets. A table with one target keeps the marker of a
// lost copy before that of a link and before a second project, whose readers would otherwise read the copy. The marker also
// stands where a second item has no keys yet, or the key fill would find the row at each pass.
func TestALostCopyStaysClosedWhateverElseItNames(t *testing.T) {
	t.Parallel()
	const items, rows = "marked_items", "marked_rows"
	for each, want := range map[bool]string{
		true:  "1 {*,SEEDB}, 2 {!,SEEDB}, 3 {!,*,SEEDB}, 4 {!}, 5 {SEEDB}",
		false: "1 *, 2 !, 3 !, 4 !, 5 SEEDB",
	} {
		t.Run(fmt.Sprintf("list=%t", each), func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedContentProjects(t, database)
			item := from{rowOf(items, "p.id = t.item_id")}
			classes := RowSecurityList{
				items: {Class: RowSecurityProject, KeyOrder: []string{"id"}, LockOrder: 100},
				rows: {Class: RowSecurityLink, EachTarget: each, NobodyWhen: noneOf(item), EveryProjectWhen: "t.linked", KeyOrder: []string{"id"}, LockOrder: 200,
					Parents: item, Owner: deploymentOwned, Targets: from{rowOf(items, "p.id = t.other_id")}},
			}
			changeRow(t, database, `create table marked_items (id int primary key, project_key text);
				create table marked_rows (id int primary key, item_id int, other_id int, linked boolean, project_key text)`)
			statements, err := rowSecuritySQL(classes, []string{items, rows})
			if err != nil {
				t.Fatal(err)
			}
			policy, err := rowSecurityPolicySQL(classes, rows)
			if err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, statements.Columns[items]+statements.Columns[rows]+statements.Stamps+policy+`grant select on marked_rows to dispatch_app`)
			changeRow(t, database, `insert into marked_items values (1, 'SEEDA'), (2, 'SEEDB'), (3, null);
				insert into marked_rows (id, item_id, other_id, linked) values (1, 1, 2, true), (2, 9, 2, false), (3, 9, 2, true), (4, 9, 3, false), (5, 1, 2, false)`)
			contentWant(t, database, `select string_agg(id || ' ' || coalesce(`+classes[rows].TargetColumn()+`::text, 'no keys'), ', ' order by id) from marked_rows`, want)
			statement, err := classes.fillStatement(rows)
			if err != nil {
				t.Fatal(err)
			}
			if changed := markerCopyPass(t, database, statement); changed != 0 {
				t.Errorf("a pass of the key fill changed %d rows that have their keys, so it never ends", changed)
			}
			changeRow(t, database, `update projects set visibility = 'private', owner = 'carol@example.com' where key = 'SEEDB'`)
			for sees, want := range map[string]string{"SEEDA": "", "SEEDA,SEEDB": "5", "SEEDA,SEEDB,*": "1 5"} {
				readAsTextSearcher(t, database, Viewer{Person: "carol", Open: true}, func(tx pgx.Tx) {
					var read string
					if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_sees', $1, true)`, sees); err != nil {
						t.Fatal(err)
					}
					if err := tx.QueryRow(t.Context(), `select coalesce(string_agg(id::text, ' ' order by id), '') from marked_rows`).Scan(&read); err != nil || read != want {
						t.Errorf("a full member who sees %s reads the rows %q (%v), want %q", sees, read, err, want)
					}
				})
			}
		})
	}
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
