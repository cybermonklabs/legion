package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/eventidtest"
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

const messageTablesGone = 20270101080000

// openTestStoreWithMessages opens the schema between 20270101070000_messages_left and the drop of the message tables, which
// the rules of an earlier stage name.
func openTestStoreWithMessages(t *testing.T) *Store {
	t.Helper()
	return openMigratedTestStore(t, migrationBefore(t, messageTablesGone))
}

func openStoreThatServed(t *testing.T) *Store {
	t.Helper()
	database := openTestStoreWithMessages(t)
	changeRow(t, database, `insert into server_build_announcements (commit) values ('a-build')`)
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	return database
}

func TestTheFunctionListIsTheMigratedDatabases(t *testing.T) {
	t.Parallel()
	var parserCompile errgroup.Group
	parserCompile.Go(func() error { return eventidtest.Walk("select 1", eventidtest.Visitor{}) })
	t.Cleanup(func() { _ = parserCompile.Wait() })
	db := openStoreThatServed(t)
	list := migrationFunctions(t, "")
	if err := parserCompile.Wait(); err != nil {
		t.Fatal(err)
	}
	for _, difference := range functionListDifferences(t, db.Pool, list) {
		t.Error(difference)
	}
}

func TestAFunctionMadeByAnExecuteDiffersFromTheList(t *testing.T) {
	t.Parallel()
	db := openMigratedTestStore(t, latestVersion)
	for _, row := range []struct{ name, function, create, want string }{
		{
			name:     "a reading function replaced by a writing one",
			function: "request_keys_wire_answer",
			create: `create or replace function request_keys_wire_answer() returns trigger language plpgsql as $f$
				begin insert into request_key_steps values (new.login); return new; end $f$`,
			want: "request_keys_wire_answer: the list says Read, the database Write",
		},
		{
			name:     "a writing overload of a reading function",
			function: "request_keys_wire_answer",
			create:   `create function request_keys_wire_answer(n int) returns int language sql as $f$delete from things returning n$f$`,
			want:     "request_keys_wire_answer: the list says Read, the database Write",
		},
		{
			name:     "a function that the list lacks",
			function: "fixture_unlisted",
			create:   `create function fixture_unlisted() returns int language sql as $f$select 1$f$`,
			want:     "fixture_unlisted: the list lacks it, the database Read",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture := "do $do$ begin set local check_function_bodies = off; execute $create$" + row.create + "$create$; end $do$"
			tx, err := db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if _, err := pgxConnOf(tx).Exec(t.Context(), fixture); err != nil {
				t.Fatal(err)
			}
			if got := functionListDifferences(t, tx, migrationFunctions(t, fixture), row.function); !slices.Equal(got, []string{row.want}) {
				t.Errorf("differences %q, want %q", got, row.want)
			}
		})
	}
}

func functionListDifferences(t *testing.T, db Queryer, list map[string]Class, only ...string) []string {
	t.Helper()
	rows, err := db.Query(t.Context(), `
		select proname::text as name, pg_get_functiondef(oid) as definition from pg_proc
		where pronamespace = 'public'::regnamespace and prokind in ('f', 'p')
		  and (cardinality($1::text[]) = 0 or proname = any($1))
		  and not exists (select from pg_depend where classid = 'pg_proc'::regclass and objid = pg_proc.oid and deptype = 'e')`, append([]string{}, only...))
	if err != nil {
		t.Fatal(err)
	}
	functions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Name, Definition string }])
	if err != nil {
		t.Fatal(err)
	}
	classes := make([]Class, len(functions))
	var nested sync.Map
	var reading errgroup.Group
	reading.SetLimit(runtime.GOMAXPROCS(0))
	for i, function := range functions {
		reading.Go(func() error {
			class, err := definitionClass(function.Definition, list, &nested)
			if err != nil {
				return fmt.Errorf("read %s: %w", function.Name, err)
			}
			classes[i] = class
			return nil
		})
	}
	if err := reading.Wait(); err != nil {
		t.Fatal(err)
	}
	database := make(map[string]Class)
	for i, function := range functions {
		database[function.Name] = max(database[function.Name], classes[i])
	}
	var differences []string
	for name, class := range database {
		if listed, held := list[name]; !held {
			differences = append(differences, fmt.Sprintf("%s: the list lacks it, the database %v", name, class))
		} else if listed != class {
			differences = append(differences, fmt.Sprintf("%s: the list says %v, the database %v", name, listed, class))
		}
	}
	for name, listed := range list {
		if _, held := database[name]; !held && (len(only) == 0 || slices.Contains(only, name)) {
			differences = append(differences, fmt.Sprintf("%s: the list says %v, the database lacks it", name, listed))
		}
	}
	slices.Sort(differences)
	return differences
}

var errDefinitionWrites = errors.New("the definition writes")

type nestedClass struct {
	class Class
	err   error
}

func definitionClass(definition string, list map[string]Class, nested *sync.Map) (Class, error) {
	class := Read
	err := eventidtest.Walk(definition, eventidtest.Visitor{
		SQLNode: func(kind string, body json.RawMessage, _ string) error {
			switch kind {
			case "FuncCall":
				fields, _ := eventidtest.ObjectFields(body)
				names, _ := eventidtest.RawList(fields["funcname"])
				if len(names) == 0 {
					return fmt.Errorf("a call with no name: %s", body)
				}
				class = max(class, sqlclass.Call(eventidtest.RawStringValue(names[len(names)-1]), func(name string) Class { return list[name] }))
				if class == Write {
					return errDefinitionWrites
				}
			case "LockingClause", "LockStmt":
				class = max(class, Lock)
			case "CreateFunctionStmt", "ReturnStmt", "SelectStmt", "VariableSetStmt", "VariableShowStmt":
			default:
				if strings.HasSuffix(kind, "Stmt") {
					class = Write
					return errDefinitionWrites
				}
			}
			return nil
		},
		DynamicSQL: func(eventidtest.DynamicEvent) error {
			class = Write
			return errDefinitionWrites
		},
		NestedSQL: func(sql string, walk func() error) error {
			read, held := nested.Load(sql)
			if !held {
				outer := class
				class = Read
				err := walk()
				read, class = nestedClass{class, err}, outer
				nested.Store(sql, read)
			}
			text := read.(nestedClass)
			class = max(class, text.class)
			return text.err
		},
	})
	if errors.Is(err, errDefinitionWrites) {
		return Write, nil
	}
	return class, err
}

func TestFunctionsThatHoldOneTextHaveItsClass(t *testing.T) {
	t.Parallel()
	var nested sync.Map
	for _, row := range []struct {
		body string
		want Class
	}{
		{"delete from things;", Write},
		{"execute 'delete from things';", Write},
		{"perform pg_advisory_xact_lock(1);", Lock},
		{"new.seen := exists (select from things for update);", Lock},
		{"new.seen := exists (select from things);", Read},
	} {
		for _, name := range []string{"first", "second"} {
			definition := "create function " + name + "() returns trigger language plpgsql as $f$ begin " + row.body + " return new; end $f$"
			if class, err := definitionClass(definition, nil, &nested); err != nil || class != row.want {
				t.Errorf("the %s function of %q: %v, %v, want %v", name, row.body, class, err, row.want)
			}
		}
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
		"quoted_cursor_writer":   Write,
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
