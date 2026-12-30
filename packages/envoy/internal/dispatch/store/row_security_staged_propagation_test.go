package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestNewestSchemaPropagationFunctionsMatchFinalStageByteForByte(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)

	readDefinitions := func(t *testing.T, query func(sql string) (pgx.Rows, error)) map[string]string {
		t.Helper()
		rows, err := query(`select replace(p.proname::text, '_row_security_propagate', ''), pg_get_functiondef(p.oid)
			from pg_proc p
			where p.pronamespace = 'public'::regnamespace and p.proname like '%\_row\_security\_propagate'
			order by p.proname`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		defs := map[string]string{}
		for rows.Next() {
			var name, def string
			if err := rows.Scan(&name, &def); err != nil {
				t.Fatal(err)
			}
			defs[name] = def
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return defs
	}

	installed := readDefinitions(t, func(sql string) (pgx.Rows, error) {
		return database.Pool.Query(ctx, sql)
	})
	if len(installed) == 0 {
		t.Fatal("newest schema holds no propagation functions")
	}

	renderInRolledBackTx := func(t *testing.T, classes RowSecurityList) map[string]string {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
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
			if _, err := tx.Exec(ctx, propagationFunctionOnly(sql)); err != nil {
				t.Fatalf("install rendered %s propagation: %v", parent, err)
			}
		}
		defs := readDefinitions(t, func(sql string) (pgx.Rows, error) {
			return tx.Query(ctx, sql)
		})
		for name := range defs {
			if !rendered[name] {
				delete(defs, name)
			}
		}
		return defs
	}

	for _, stage := range []struct {
		name    string
		classes RowSecurityList
	}{
		// 20261230082337_ask_question_refs replaced asks_row_security_propagate after the content stages.
		{"final_content_and_ask_references", withAskReferences(contentFinalRegistry())},
	} {
		t.Run(stage.name, func(t *testing.T) {
			want := renderInRolledBackTx(t, stage.classes)
			if !maps.Equal(installed, want) {
				all := slices.Sorted(maps.Keys(installed))
				for name := range want {
					if !slices.Contains(all, name) {
						all = append(all, name)
					}
				}
				slices.Sort(all)
				for _, name := range all {
					if installed[name] != want[name] {
						t.Errorf("%s_row_security_propagate differs from newest schema\ninstalled:\n%s\nrendered:\n%s", name, installed[name], want[name])
					}
				}
			}
		})
	}

	t.Run("control_a_table_that_is_gone_changes_its_parents_function", func(t *testing.T) {
		classes := withAskReferences(contentFinalRegistry())
		delete(classes, "comment_mentions")
		var changed []string
		for name, definition := range renderInRolledBackTx(t, classes) {
			if definition != installed[name] {
				changed = append(changed, name)
			}
		}
		if !slices.Equal(changed, []string{"comments"}) {
			t.Errorf("without comment_mentions the functions of %v differ, want comments alone", changed)
		}
	})

	t.Run("control_the_content_stages_alone_miss_the_ask_references", func(t *testing.T) {
		var changed []string
		for name, definition := range renderInRolledBackTx(t, contentFinalRegistry()) {
			if definition != installed[name] {
				changed = append(changed, name)
			}
		}
		if !slices.Equal(changed, []string{"asks"}) {
			t.Errorf("without ask_question_refs the functions of %v differ, want asks alone", changed)
		}
	})
}

func propagationFunctionOnly(rendered string) string {
	function, _, found := strings.Cut(rendered, "\ncreate or replace trigger ")
	if found {
		return function + "\n"
	}
	return rendered
}
