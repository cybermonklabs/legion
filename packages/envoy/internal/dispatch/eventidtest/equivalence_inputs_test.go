package eventidtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	projectionCaller = "../api/tests/issues/projection_sql_guard_test.go"
	functionCaller   = "../store/sqlfunctions_test.go"
)

type walkInput struct {
	name, sql string
}

type fixedWalkInput struct {
	walkInput
	statement       string
	writes, reasons map[string]int
}

type fixedWalkInventory struct {
	writes, reasons, functions, statements map[string]int
}

var dynamicPLpgSQLWalkInputs = []fixedWalkInput{
	{walkInput{"a for loop over an execute", `do $$
declare
  r record;
begin
  for r in execute 'delete from comments returning id' loop
  end loop;
end $$`}, "PLpgSQL_stmt_dynfors", map[string]int{"DeleteStmt": 1}, nil},
	{walkInput{"an open for execute", `do $$
declare
  c refcursor;
begin
  open c for execute 'update comments set body = body returning id';
end $$`}, "PLpgSQL_stmt_open", map[string]int{"UpdateStmt": 1}, nil},
	{walkInput{"a return query execute", `create function returned_comments() returns setof bigint language plpgsql as $$
begin
  return query execute 'insert into comments default values returning id';
end $$`}, "PLpgSQL_stmt_return_query", map[string]int{"InsertStmt": 1}, nil},
	{walkInput{"a cursor for loop", `do $$
declare
  c cursor for select id from comments;
begin
  for r in c loop
    delete from comments where id = r.id;
  end loop;
end $$`}, "PLpgSQL_stmt_forc", map[string]int{"DeleteStmt": 1}, nil},
}

var dynamicPLpgSQLInventory = fixedWalkInventory{
	writes: map[string]int{"DeleteStmt": 2, "InsertStmt": 1, "UpdateStmt": 1},
	statements: map[string]int{
		"PLpgSQL_stmt_dynfors": 1, "PLpgSQL_stmt_open": 1, "PLpgSQL_stmt_return_query": 1, "PLpgSQL_stmt_forc": 1,
	},
}

var functionTextWalkInputs = []fixedWalkInput{
	{walkInput{"ts_stat of a constant query",
		`select word from ts_stat('with gone as (delete from comments returning body) select to_tsvector(body) from gone')`},
		"", map[string]int{"DeleteStmt": 1}, nil},
	{walkInput{"ts_stat of a built query", `select word from ts_stat(format('select %s', 'body'))`},
		"", nil, map[string]int{"ts_stat": 1}},
	{walkInput{"ts_stat of text that is no query", `select word from ts_stat('not a query')`},
		"", nil, map[string]int{"unreadable ts_stat": 1}},
	{walkInput{"ts_stat with no argument", `select ts_stat()`},
		"", nil, map[string]int{"ts_stat": 1}},
	{walkInput{"ts_rewrite of a constant query",
		`select ts_rewrite('a'::tsquery, 'with changed as (update comments set body = body returning body) select to_tsquery(body), ''b''::tsquery from changed')`},
		"", map[string]int{"UpdateStmt": 1}, nil},
	{walkInput{"ts_rewrite of a built query", `select ts_rewrite('a'::tsquery, command) from pending_commands`},
		"", nil, map[string]int{"ts_rewrite": 1}},
	{walkInput{"ts_rewrite of three tsqueries", `select ts_rewrite('a'::tsquery, 'a'::tsquery, 'b'::tsquery)`},
		"", nil, nil},
	{walkInput{"functions that run remote or XML query text",
		`select dblink('a', 'b'), public.dblink_exec('a', 'b'), dblink_open('c', 'select 1'), dblink_send_query('a', 'b'),
  query_to_xml('select 1', true, true, ''), query_to_xmlschema('select 1', true, true, ''),
  query_to_xml_and_xmlschema('select 1', true, true, '')`},
		"", nil, map[string]int{
			"dblink": 1, "dblink_exec": 1, "dblink_open": 1, "dblink_send_query": 1,
			"query_to_xml": 1, "query_to_xmlschema": 1, "query_to_xml_and_xmlschema": 1,
		}},
}

var functionTextInventory = fixedWalkInventory{
	writes: map[string]int{"DeleteStmt": 1, "UpdateStmt": 1},
	reasons: map[string]int{
		"ts_stat": 2, "unreadable ts_stat": 1, "ts_rewrite": 1,
		"dblink": 1, "dblink_exec": 1, "dblink_open": 1, "dblink_send_query": 1,
		"query_to_xml": 1, "query_to_xmlschema": 1, "query_to_xml_and_xmlschema": 1,
	},
	functions: map[string]int{
		"ts_stat": 4, "ts_rewrite": 3, "format": 1, "to_tsvector": 1, "to_tsquery": 1,
		"dblink": 1, "dblink_exec": 1, "dblink_open": 1, "dblink_send_query": 1,
		"query_to_xml": 1, "query_to_xmlschema": 1, "query_to_xml_and_xmlschema": 1,
	},
}

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func migrationWalkInputs(t *testing.T) []walkInput {
	t.Helper()
	migrations := store.Migrations()
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	var inputs []walkInput
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			t.Fatalf("unexpected migration input %s", entry.Name())
		}
		body, err := fs.ReadFile(migrations, "migrations/"+entry.Name())
		if err != nil || len(body) == 0 {
			t.Fatalf("read migration %s: %d bytes, %v", entry.Name(), len(body), err)
		}
		inputs = append(inputs, walkInput{entry.Name(), string(body)})
	}
	if len(inputs) == 0 {
		t.Fatal("no migrations were read")
	}
	return inputs
}

func catalogueWalkInputs(t *testing.T, fixtures *ast.FuncDecl) []walkInput {
	t.Helper()
	db := storetest.Open(t)
	ctx := t.Context()
	rows, err := db.Pool.Query(ctx, `
		select 'routine', p.oid::regprocedure::text, pg_get_functiondef(p.oid)
		from pg_proc p join pg_language l on l.oid = p.prolang
		where p.prokind in ('f', 'p') and (
		    (p.pronamespace = current_schema()::regnamespace and l.lanname in ('sql', 'plpgsql'))
		    or (p.pronamespace = 'public'::regnamespace and not exists (
			select from pg_depend where classid = 'pg_proc'::regclass and objid = p.oid and deptype = 'e'
		    ))
		)
		union all
		select 'trigger', n.nspname || '.' || c.relname || '.' || t.tgname, pg_get_functiondef(p.oid)
		from pg_trigger t join pg_class c on c.oid = t.tgrelid
		join pg_namespace n on n.oid = c.relnamespace
		join pg_proc p on p.oid = t.tgfoid join pg_language l on l.oid = p.prolang
		where not t.tgisinternal and n.nspname = current_schema()
		  and p.prokind in ('f', 'p') and l.lanname in ('sql', 'plpgsql')
		order by 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var inputs []walkInput
	counts := map[string]int{}
	for rows.Next() {
		var kind, label, sql string
		if err := rows.Scan(&kind, &label, &sql); err != nil {
			t.Fatal(err)
		}
		inputs = append(inputs, walkInput{kind + " " + label, sql})
		counts[kind]++
	}
	if err := rows.Err(); err != nil || counts["routine"] == 0 || counts["trigger"] == 0 {
		t.Fatalf("read stored routines and triggers: %v, %v", counts, err)
	}
	for _, fixture := range fixtureRows(t, fixtures, "create") {
		name := fixture["function"]
		t.Run(fixture["name"], func(t *testing.T) {
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			sql := fixtureString(t, assignment(t, fixtures, "fixture"), map[string]string{"row.create": fixture["create"]})
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
			rows, err := tx.Query(ctx, `select pg_get_functiondef(oid) from pg_proc
				where pronamespace = 'public'::regnamespace and proname = $1 and prokind in ('f', 'p') order by oid`, name)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			n := 0
			for rows.Next() {
				var definition string
				if err := rows.Scan(&definition); err != nil {
					t.Fatal(err)
				}
				inputs = append(inputs, walkInput{fixture["name"] + " " + name, definition})
				n++
			}
			if err := rows.Err(); err != nil || n == 0 {
				t.Fatalf("read the installed %s definitions: %d, %v", name, n, err)
			}
		})
	}
	return inputs
}

func sourceFile(t *testing.T, path string) *ast.File {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func declaration(t *testing.T, file *ast.File, name string) *ast.FuncDecl {
	t.Helper()
	for _, d := range file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok && f.Name.Name == name {
			return f
		}
	}
	t.Fatalf("missing caller %s", name)
	return nil
}

func assignment(t *testing.T, scope ast.Node, name string) ast.Expr {
	t.Helper()
	var values []ast.Expr
	ast.Inspect(scope, func(n ast.Node) bool {
		if stmt, ok := n.(*ast.AssignStmt); ok && stmt.Tok == token.DEFINE && len(stmt.Lhs) == 1 && len(stmt.Rhs) == 1 {
			if id, ok := stmt.Lhs[0].(*ast.Ident); ok && id.Name == name {
				values = append(values, stmt.Rhs[0])
			}
		}
		return true
	})
	if len(values) != 1 {
		t.Fatalf("found %d declarations for %s, want one", len(values), name)
	}
	return values[0]
}

func fixtureString(t *testing.T, expression ast.Expr, values map[string]string) string {
	t.Helper()
	switch e := expression.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			value, err := strconv.Unquote(e.Value)
			if err != nil {
				t.Fatal(err)
			}
			return value
		}
	case *ast.Ident:
		if value, ok := values[e.Name]; ok {
			return value
		}
	case *ast.SelectorExpr:
		if id, ok := e.X.(*ast.Ident); ok {
			if value, ok := values[id.Name+"."+e.Sel.Name]; ok {
				return value
			}
		}
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return fixtureString(t, e.X, values) + fixtureString(t, e.Y, values)
		}
	}
	t.Fatalf("unsupported SQL fixture expression %T", expression)
	return ""
}

func fixtureRows(t *testing.T, scope ast.Node, required string) []map[string]string {
	t.Helper()
	var rows []map[string]string
	ast.Inspect(scope, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		fields := map[string]ast.Expr{}
		for _, elem := range lit.Elts {
			if kv, ok := elem.(*ast.KeyValueExpr); ok {
				if key, ok := kv.Key.(*ast.Ident); ok {
					fields[key.Name] = kv.Value
				}
			}
		}
		if _, ok := fields[required]; !ok {
			return true
		}
		rows = append(rows, map[string]string{
			"name":   fixtureString(t, fields["name"], nil),
			required: fixtureString(t, fields[required], nil),
		})
		if required == "create" {
			rows[len(rows)-1]["function"] = fixtureString(t, fields["function"], nil)
		}
		return false
	})
	if len(rows) == 0 {
		t.Fatalf("no caller fixture has a %s field", required)
	}
	return rows
}

func storeWalkFixtures(t *testing.T, file *ast.File) []walkInput {
	t.Helper()
	warmup := declaration(t, file, "TestTheFunctionListIsTheMigratedDatabases")
	var inputs []walkInput
	ast.Inspect(warmup, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && isCall(call, "eventidtest", "Walk") {
			inputs = append(inputs, walkInput{"store parser warmup", fixtureString(t, call.Args[0], nil)})
		}
		return true
	})
	if len(inputs) != 1 {
		t.Fatalf("found %d store warmup calls, want one", len(inputs))
	}
	fn := declaration(t, file, "TestFunctionsThatHoldOneTextHaveItsClass")
	template := assignment(t, fn, "definition")
	var names, bodies []string
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		rangeStmt, ok := n.(*ast.RangeStmt)
		if !ok {
			return true
		}
		lit, ok := rangeStmt.X.(*ast.CompositeLit)
		if !ok {
			t.Fatalf("unexpected fixture range %T", rangeStmt.X)
		}
		for _, elem := range lit.Elts {
			if row, ok := elem.(*ast.CompositeLit); ok {
				bodies = append(bodies, fixtureString(t, row.Elts[0], nil))
			} else {
				names = append(names, fixtureString(t, elem, nil))
			}
		}
		return true
	})
	if len(names) == 0 || len(bodies) == 0 {
		t.Fatalf("store nested fixtures: %d names, %d bodies", len(names), len(bodies))
	}
	for _, name := range names {
		for i, body := range bodies {
			sql := fixtureString(t, template, map[string]string{"name": name, "row.body": body})
			inputs = append(inputs, walkInput{fmt.Sprintf("store %s %d", name, i), sql})
		}
	}
	return inputs
}

func isCall(call *ast.CallExpr, pkg, name string) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != name {
		return false
	}
	id, ok := selector.X.(*ast.Ident)
	return ok && id.Name == pkg
}
