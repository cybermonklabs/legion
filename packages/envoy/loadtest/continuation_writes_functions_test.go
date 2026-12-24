package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// writesFunction is a function as continuation-writes-capabilities.sql lists it: pg_catalog's, or
// the named extension's in whatever schema holds it, by its name and argument types.
type writesFunction struct{ source, name, arguments string }

func (f writesFunction) String() string {
	return f.name + "(" + f.arguments + ") of " + f.source
}

var (
	writesListedFunction = regexp.MustCompile(`\('(pg_catalog|pg_walinspect)', '([a-z_0-9]+)', '([^']*)'\)`)
	writesCalledFunction = regexp.MustCompile(`:(?:funcid|aggfnoid|winfnoid|opfuncid) (\d+)`)
	writesFormatVerb     = regexp.MustCompile(`%(?:\[\d+\])?[a-z]`)
	writesInspectVerb    = regexp.MustCompile(`%(?:\[1\])?s\.pg_get_wal_`)
	writesQueryWords     = []string{"select", "with", "insert", "update", "delete", "values"}
)

// TestContinuationWritesCapabilitiesNameEachFunctionItsStatementsCall holds the capability list
// to the write phases' statements: each function a statement calls, as PostgreSQL resolves it in
// the statement's rewritten tree (debug_print_rewritten), which holds each view the statement
// reads by its own query and each operator by its function (:opfuncid), is a row of the list's
// functions, and the list names no other, so the check before any change, and copy_preflight's
// before a copy's boot, refuse a server that lacks one or a login that may not execute it.
func TestContinuationWritesCapabilitiesNameEachFunctionItsStatementsCall(t *testing.T) {
	t.Parallel()
	statements := writesSentStatements(t)
	db := storetest.Open(t)
	config, err := pgx.ParseConfig(db.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var trees []string
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		mu.Lock()
		defer mu.Unlock()
		trees = append(trees, notice.Detail)
	}
	ctx := testwait.Context(t)
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	writesTestExec(t, conn, "create extension if not exists pg_walinspect")
	var schema string
	if err := conn.QueryRow(ctx, "select extnamespace::regnamespace::text from pg_extension where extname = 'pg_walinspect'").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	called := map[writesFunction][]string{}
	for _, statement := range statements {
		text := writesFillVerbs(t, statement, pgx.Identifier{schema}.Sanitize())
		writesTestExec(t, conn, "set debug_print_rewritten = on; set client_min_messages = log")
		mu.Lock()
		trees = nil
		mu.Unlock()
		_, err := conn.PgConn().Prepare(ctx, "", text, nil)
		writesTestExec(t, conn, "reset client_min_messages; reset debug_print_rewritten")
		if err != nil {
			t.Fatalf("PostgreSQL does not parse a statement of the write phases: %v\n%s", err, text)
		}
		mu.Lock()
		var oids []uint32
		for _, tree := range trees {
			for _, m := range writesCalledFunction.FindAllStringSubmatch(tree, -1) {
				oid, err := strconv.ParseUint(m[1], 10, 32)
				if err != nil {
					t.Fatal(err)
				}
				if oid != 0 {
					oids = append(oids, uint32(oid))
				}
			}
		}
		mu.Unlock()
		rows, err := conn.Query(ctx, `select coalesce(e.extname, n.nspname), p.proname, pg_catalog.oidvectortypes(p.proargtypes)
  from pg_proc p join pg_namespace n on n.oid = p.pronamespace
  left join pg_depend d on d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e'
  left join pg_extension e on e.oid = d.refobjid
 where p.oid = any($1::oid[])`, oids)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var f writesFunction
			if err := rows.Scan(&f.source, &f.name, &f.arguments); err != nil {
				t.Fatal(err)
			}
			called[f] = append(called[f], strconv.Quote(writesFirstLine(text)))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	if len(called) == 0 {
		t.Fatalf("the rewritten trees of %d statements named no function: debug_print_rewritten no longer writes :funcid", len(statements))
	}
	listed := map[writesFunction]bool{}
	for _, m := range writesListedFunction.FindAllStringSubmatch(writesCapabilitiesStatement, -1) {
		listed[writesFunction{m[1], m[2], m[3]}] = true
	}
	for _, f := range slices.SortedFunc(maps.Keys(called), writesCompareFunctions) {
		if !listed[f] {
			t.Errorf("a statement of the write phases calls %s, which continuation-writes-capabilities.sql does not list: %s", f, strings.Join(called[f], "; "))
		}
	}
	for _, f := range slices.SortedFunc(maps.Keys(listed), writesCompareFunctions) {
		if called[f] == nil {
			t.Errorf("continuation-writes-capabilities.sql lists %s, which no statement of the write phases calls", f)
		}
	}
}

func writesCompareFunctions(a, b writesFunction) int {
	return strings.Compare(a.String(), b.String())
}

func writesFirstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}

// writesFillVerbs gives a statement's format verbs the values the write phases give them: the
// schema that holds pg_walinspect before a function of it, and pg_stat_checkpointer as the
// checkpoint counters a snapshot reads.
func writesFillVerbs(t *testing.T, statement, schema string) string {
	t.Helper()
	text := writesInspectVerb.ReplaceAllLiteralString(statement, schema+".pg_get_wal_")
	text = strings.ReplaceAll(text, "from %s c", "from pg_catalog.pg_stat_checkpointer c")
	if verb := writesFormatVerb.FindString(text); verb != "" {
		t.Fatalf("a statement of the write phases holds a format verb %s whose value this test does not know:\n%s", verb, statement)
	}
	return text
}

// writesSentStatements is each query the write phases send, read from this package's source:
// every SQL text that continuation_writes.go holds, or that a package function, a method of
// continuationWrites or a package constant or variable it reaches holds. A statement whose first
// word starts no query (a utility command, which calls no function) and the capability statement
// itself are left out.
func writesSentStatements(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string]*ast.FuncDecl{}
	methods := map[string]*ast.FuncDecl{}
	values := map[string]ast.Expr{}
	var start []ast.Node
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					funcs[d.Name.Name] = d
				} else if writesReceiver(d.Recv) == "continuationWrites" {
					methods[d.Name.Name] = d
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if v, ok := spec.(*ast.ValueSpec); ok {
						for i, name := range v.Names {
							if i < len(v.Values) {
								values[name.Name] = v.Values[i]
							}
						}
					}
				}
			}
			if path == "continuation_writes.go" {
				start = append(start, decl)
			}
		}
	}
	if len(start) == 0 {
		t.Fatal("continuation_writes.go is not beside the test")
	}
	embedded := map[string]string{"writesCapabilitiesStatement": writesCapabilitiesStatement}
	var fold func(ast.Expr) (string, bool)
	fold = func(e ast.Expr) (string, bool) {
		switch e := e.(type) {
		case *ast.BasicLit:
			if e.Kind != token.STRING {
				return "", false
			}
			s, err := strconv.Unquote(e.Value)
			return s, err == nil
		case *ast.ParenExpr:
			return fold(e.X)
		case *ast.Ident:
			if s, ok := embedded[e.Name]; ok {
				return s, true
			}
			if v, ok := values[e.Name]; ok {
				return fold(v)
			}
		case *ast.BinaryExpr:
			if e.Op == token.ADD {
				a, aok := fold(e.X)
				b, bok := fold(e.Y)
				return a + b, aok && bok
			}
		}
		return "", false
	}
	leading := func(e ast.Expr) string {
		for {
			switch x := e.(type) {
			case *ast.BinaryExpr:
				e = x.X
			case *ast.ParenExpr:
				e = x.X
			default:
				s, _ := fold(x)
				return s
			}
		}
	}
	seen := map[ast.Node]bool{}
	queue := slices.Clone(start)
	for _, n := range start {
		seen[n] = true
	}
	enqueue := func(n ast.Node) {
		if !seen[n] {
			seen[n] = true
			queue = append(queue, n)
		}
	}
	reach := func(n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Ident:
				if d, ok := funcs[n.Name]; ok {
					enqueue(d)
				}
				if v, ok := values[n.Name]; ok {
					enqueue(v)
				}
			case *ast.SelectorExpr:
				if d, ok := methods[n.Sel.Name]; ok {
					enqueue(d)
				}
			}
			return true
		})
	}
	sent := map[string]bool{}
	classify := func(e ast.Expr) {
		fields := strings.Fields(strings.ToLower(leading(e)))
		if len(fields) < 2 || !slices.Contains(writesQueryWords, fields[0]) {
			return
		}
		text, ok := fold(e)
		if !ok {
			t.Fatalf("a statement of the write phases is built at run time, so this test cannot read its calls: %q", leading(e))
		}
		if !strings.Contains(text, writesCapabilitiesStatement) {
			sent[strings.TrimSpace(text)] = true
		}
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BinaryExpr:
				if n.Op == token.ADD {
					classify(n)
					reach(n)
					return false
				}
			case *ast.BasicLit:
				classify(n)
			case *ast.Ident, *ast.SelectorExpr:
				reach(n)
			}
			return true
		})
	}
	return slices.Sorted(maps.Keys(sent))
}

func writesReceiver(recv *ast.FieldList) string {
	if len(recv.List) == 0 {
		return ""
	}
	e := recv.List[0].Type
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}
