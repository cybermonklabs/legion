package store

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type catalogFunction struct {
	Name, Declared, Body string
}

func functionsOfPublic(t *testing.T, q Queryer) map[string]catalogFunction {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		select p.oid::regprocedure::text,
		       concat_ws(' | ', pg_get_function_arguments(p.oid), pg_get_function_result(p.oid), l.lanname, p.provolatile, p.proparallel,
		                 p.proisstrict, p.prosecdef, p.proconfig, p.proowner::regrole, p.proacl),
		       p.prosrc
		from pg_catalog.pg_proc p
		join pg_catalog.pg_language l on l.oid = p.prolang
		where p.pronamespace = 'public'::regnamespace and l.lanname in ('sql', 'plpgsql')`)
	if err != nil {
		t.Fatal(err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[catalogFunction])
	if err != nil {
		t.Fatal(err)
	}
	functions := make(map[string]catalogFunction, len(read))
	for _, function := range read {
		functions[function.Name] = function
	}
	return functions
}

func linesNotIn(body, of string) []string {
	trimmed := func(text string) []string {
		var lines []string
		for line := range strings.Lines(text) {
			if line = strings.Trim(strings.Join(strings.Fields(line), " "), ",;"); line != "" {
				lines = append(lines, line)
			}
		}
		return lines
	}
	held := trimmed(of)
	return slices.DeleteFunc(trimmed(body), func(line string) bool { return slices.Contains(held, line) })
}

// TestTheDroppedSchemaTakesOnlyTheMessagePartsOutOfAFunction: each function that testdata/dropped_schema.sql replaces keeps its
// arguments, its result, its rights, its settings and its grants, and no line of its new body is missing from the body that the
// migrations leave. So a migration that changes one of them fails here until the script takes the change in.
func TestTheDroppedSchemaTakesOnlyTheMessagePartsOutOfAFunction(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	script, err := os.ReadFile("testdata/dropped_schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	migrated := functionsOfPublic(t, database.Pool)
	execFixture(t, t.Context(), database, "the dropped schema", string(script))
	replaced := 0
	for name, function := range functionsOfPublic(t, database.Pool) {
		before, held := migrated[name]
		if !held {
			t.Errorf("the script makes %s, which no migration makes", name)
			continue
		}
		if before == function {
			continue
		}
		replaced++
		if before.Declared != function.Declared {
			t.Errorf("the script changes how %s is declared:\n%s\nand the migrations leave\n%s", name, function.Declared, before.Declared)
		}
		for _, line := range linesNotIn(function.Body, before.Body) {
			t.Errorf("%s: the migrations leave no line %q", name, line)
		}
	}
	if replaced == 0 {
		t.Fatal("the script replaces no function, so nothing was compared")
	}
}
