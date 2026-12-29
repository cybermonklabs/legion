package store

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/functionlist"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

func TestTheMigrationsFunctionListIsTheMigrations(t *testing.T) {
	t.Parallel()
	classes, err := functionlist.Read(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	want, err := functionlist.Source(classes)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("sqlfunctions_generated.go")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("sqlfunctions_generated.go does not match the shipped migrations; run go generate ./internal/dispatch/store from packages/envoy")
	}
}

func TestTheFunctionListHoldsEachFunctionOfTheMigratedDatabase(t *testing.T) {
	t.Parallel()
	classes, err := functionlist.Read(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := openMigratedTestStore(t, latestVersion).Pool.Query(t.Context(), `
		select distinct proname::text from pg_proc
		where pronamespace = 'public'::regnamespace
		  and not exists (select from pg_depend where classid = 'pg_proc'::regclass and objid = pg_proc.oid and deptype = 'e')
		order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	want, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(classes)); !slices.Equal(got, want) {
		lacks := func(names, in []string) []string {
			return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return slices.Contains(in, name) })
		}
		t.Errorf("the functions read from the migrations lack %q of the migrated database, and hold %q that it lacks", lacks(want, got), lacks(got, want))
	}
}

func TestTheFunctionListReadsEveryDefinitionForm(t *testing.T) {
	t.Parallel()
	got, err := functionlist.Read(os.DirFS("testdata"), "sqlfunctions")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Class{
		"tagged_writer":          Write,
		"atomic_writer":          Write,
		"removed":                Read,
		"replaced":               Read,
		"overloaded":             Write,
		"perform_writer":         Write,
		"calling_writer":         Write,
		"direct_locker":          Lock,
		"perform_locker":         Lock,
		"transitive_locker":      Lock,
		"write_over_lock":        Write,
		"execute_writer":         Write,
		"cursor_execute_writer":  Write,
		"cursor_insert_writer":   Write,
		"cursor_update_writer":   Write,
		"bound_cursor_writer":    Write,
		"bound_cursor_is_writer": Write,
		"explain_loop_writer":    Write,
		"explain_query_writer":   Write,
		"cursor_row_locker":      Lock,
		"row_setter":             Read,
		"variable_setter":        Read,
		"table_maker":            Write,
		"analyzing_writer":       Write,
		"control_flow_reader":    Read,
		"renamed_writer":         Write,
		"renamed":                Read,
	}
	if !maps.Equal(got, want) {
		t.Errorf("fixture functions: got %v, want %v (including the $body$ writer tagged_writer, the writes through EXECUTE, EXPLAIN ANALYZE and a cursor's query, OPEN or bound, FOR or IS, a command that the reader does not know, and the trigger that only sets its own row)", got, want)
	}
	for _, sql := range []string{"select overloaded(1)", "select public.overloaded('one'::text)"} {
		if class := sqlclass.Inspect(sql, func(name string) Class { return got[name] }).Class; class != Write {
			t.Errorf("%q: got %v, want Write because another overload writes", sql, class)
		}
	}
	for name, body := range map[string]string{
		"escape string":  `E'update tasks set done = true'`,
		"Unicode string": `U&'update tasks set done = true'`,
	} {
		t.Run(name, func(t *testing.T) {
			fixture := fstest.MapFS{"sql/0001_string_body.up.sql": {
				Data: []byte("create function string_body() returns void language sql as " + body + ";"),
			}}
			_, err := functionlist.Read(fixture, "sql")
			if !errors.Is(err, functionlist.ErrUnsupportedBody) {
				t.Fatalf("reading function with body %s returned %v, want a refusal of that body form", body, err)
			}
		})
	}
}
