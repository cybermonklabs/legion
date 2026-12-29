package store

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// contentStagesAbove are the content stages that follow the first graph stage in version order.
var contentStagesAbove = []string{
	"20261226000502_retained_document_revisions", "20261226000503_retained_search_maintenance",
	"20261226000504_issue_sessions_parent", "20261227043000_session_tuple_marks",
}

func propagationDefinitions(t *testing.T, q Queryer) map[string]string {
	t.Helper()
	rows, err := q.Query(t.Context(), `select replace(p.proname::text, '_row_security_propagate', ''), pg_get_functiondef(p.oid)
		from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.proname like '%\_row\_security\_propagate'`)
	if err != nil {
		t.Fatal(err)
	}
	definitions := map[string]string{}
	var name, definition string
	if _, err := pgx.ForEachRow(rows, []any{&name, &definition}, func() error {
		definitions[name] = definition
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return definitions
}

// renderedPropagation installs the propagation functions of classes in a transaction that it takes back, and answers them
// as PostgreSQL then holds them.
func renderedPropagation(t *testing.T, database *Store, classes RowSecurityList) map[string]string {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	active := activePropagationTables(classes)
	rendered := map[string]bool{}
	for _, parent := range slices.Sorted(maps.Keys(classes)) {
		sql, err := classes.propagateSQL(parent, active)
		if err != nil {
			t.Fatalf("render %s propagation: %v", parent, err)
		}
		if sql == "" {
			continue
		}
		rendered[parent] = true
		if _, err := tx.Exec(t.Context(), propagationFunctionOnly(sql)); err != nil {
			t.Fatalf("install rendered %s propagation: %v", parent, err)
		}
	}
	definitions := propagationDefinitions(t, tx)
	maps.DeleteFunc(definitions, func(name, _ string) bool { return !rendered[name] })
	return definitions
}

func TestNewestSchemaPropagationFunctionsMatchFinalStageByteForByte(t *testing.T) {
	t.Parallel()
	for _, stage := range []struct {
		name    string
		open    func(*testing.T) *Store
		classes RowSecurityList
	}{
		{"final_composed", openTestStore, RowSecurityClasses},
		// The joined stage replaces the content stages' functions, so they stand only where those stages stand alone.
		{"final_content", func(t *testing.T) *Store {
			database := openMigratedTestStore(t, 20261225193641)
			if err := migrateSubset(t, t.Context(), database, migrationFiles, func(version int) bool {
				return slices.ContainsFunc(contentStagesAbove, func(name string) bool { return strings.HasPrefix(name, strconv.Itoa(version)+"_") })
			}); err != nil {
				t.Fatal(err)
			}
			return database
		}, contentFinalRegistry()},
	} {
		t.Run(stage.name, func(t *testing.T) {
			t.Parallel()
			database := stage.open(t)
			installed, want := propagationDefinitions(t, database.Pool), renderedPropagation(t, database, stage.classes)
			if len(installed) == 0 {
				t.Fatal("the schema holds no propagation functions")
			}
			names := maps.Clone(installed)
			maps.Copy(names, want)
			for _, name := range slices.Sorted(maps.Keys(names)) {
				if installed[name] != want[name] {
					t.Errorf("%s_row_security_propagate differs from its stage\ninstalled:\n%s\nrendered:\n%s", name, installed[name], want[name])
				}
			}

			classes := cloneRowSecurityClasses(stage.classes)
			delete(classes, "comment_mentions")
			var changed []string
			for name, definition := range renderedPropagation(t, database, classes) {
				if definition != installed[name] {
					changed = append(changed, name)
				}
			}
			if !slices.Equal(changed, []string{"comments"}) {
				t.Errorf("control: without comment_mentions the functions of %v differ, want comments alone", changed)
			}
		})
	}
}

func propagationFunctionOnly(rendered string) string {
	function, _, found := strings.Cut(rendered, "\ncreate or replace trigger ")
	if found {
		return function + "\n"
	}
	return rendered
}
