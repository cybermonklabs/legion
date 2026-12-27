package sqlsites

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"golang.org/x/tools/go/packages"
)

func scannerSet(t *testing.T) *tables.Set {
	t.Helper()
	repo := fstest.MapFS{
		".dispatch/architecture/dispatch-server.md":   {Data: []byte("---\ntitle: Dispatch\n---\n")},
		".dispatch/architecture/dispatch-alpha.md":    {Data: []byte("---\ntitle: Alpha\nparent: dispatch-server\npaths:\n  - packages/envoy/alphastore\n  - packages/envoy/pairstore\n---\n")},
		".dispatch/architecture/dispatch-beta.md":     {Data: []byte("---\ntitle: Beta\nparent: dispatch-server\npaths:\n  - packages/envoy/pairstore/beta.go\n---\n")},
		".dispatch/architecture/dispatch-api.md":      {Data: []byte("---\ntitle: API\nparent: dispatch-server\npaths:\n  - packages/envoy/api\n  - packages/envoy/audit\n  - packages/envoy/otheraudit\n---\n")},
		".dispatch/architecture/dispatch-platform.md": {Data: []byte("---\ntitle: Platform\nparent: dispatch-server\npaths:\n  - packages/envoy/platform\n  - packages/envoy/internal/dispatch/telemetry\n---\n")},
		"packages/envoy/alphastore/pkg.go":            {Data: []byte("package alphastore")},
		"packages/envoy/pairstore/alpha.go":           {Data: []byte("package pairstore")},
	}
	set, err := tables.ReadModules(repo)
	if err != nil {
		t.Fatal(err)
	}
	set.Records = map[string]tables.Record{
		"entries":   {Table: "entries", Owner: "alpha", Readers: []tables.Reader{{Package: "packages/envoy/audit"}}},
		"entry_log": {Table: "entry_log", Owner: "beta", WrittenBy: []string{"record_log"}},
	}
	set.FunctionOwners = map[string]string{"record_log": "beta", "read_entries": "alpha"}
	return set
}

func fixtureImporter(t *testing.T, fset *token.FileSet) types.Importer {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" {
		imports, err := ExportImporter(os.Getenv("TEST_SRCDIR"), os.Getenv("SQLSITES_EXPORTS"), fset)
		if err != nil {
			t.Fatal(err)
		}
		return imports
	}
	loaded, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedTypes}, "context", pgxPath, poolPath, pgconnPath, storePath)
	if err != nil || packages.PrintErrors(loaded) > 0 {
		t.Fatalf("load fixture types: %v", err)
	}
	imported := map[string]*types.Package{}
	for _, pkg := range loaded {
		imported[pkg.PkgPath] = pkg.Types
	}
	return packageImporter(imported)
}

type packageImporter map[string]*types.Package

func (i packageImporter) Import(name string) (*types.Package, error) {
	if name == "unsafe" {
		return types.Unsafe, nil
	}
	return i[name], nil
}

func TestScanSQLSites(t *testing.T) {
	fset := token.NewFileSet()
	imports := fixtureImporter(t, fset)
	for _, test := range []struct {
		name, dir, file, source string
		want                    []string
	}{
		{"literal call outside store", "api", "api.go", `import "context"; type runner interface{Exec(context.Context,string,...any)error}; func New(ctx context.Context,r runner){r.Exec(ctx,"select * from entries")}`, []string{"place"}},
		{"constant counted once", "api", "api.go", `import "context"; type runner interface{Exec(context.Context,string,...any)error}; func New(ctx context.Context,r runner){r.Exec(ctx,"select "+"1")}`, []string{"place"}},
		{"two statements in function", "api", "api.go", `func New(){_="select 1";_="select 2"}`, []string{"place", "place"}},
		{"dynamic in store", "alphastore", "store.go", `import "context";type runner interface{Exec(context.Context,string,...any)error};func New(ctx context.Context,r runner,sql string){r.Exec(ctx,sql)}`, []string{"dynamic"}},
		{"invalid SQL in store", "alphastore", "store.go", `import "context";type runner interface{Exec(context.Context,string,...any)error};func New(ctx context.Context,r runner){r.Exec(ctx,"select from where")}`, []string{"dynamic"}},
		{"unknown target", "alphastore", "store.go", `func New(){_="delete from missing"}`, []string{"dynamic"}},
		{"foreign insert in store", "alphastore", "store.go", `func New(){_="insert into entry_log values(1)"}`, []string{"owner"}},
		{"own insert in store", "alphastore", "store.go", `func New(){_="insert into entries values(1)"}`, nil},
		{"mixed module package", "pairstore", "beta.go", `func New(){_="insert into entries values(1)"}`, []string{"owner"}},
		{"mixed module own write", "pairstore", "beta.go", `func New(){_="insert into entry_log values(1)"}`, nil},
		{"writing SQL function call", "alphastore", "store.go", `func New(){_="select public.record_log()"}`, []string{"owner"}},
		{"reading SQL function call", "alphastore", "store.go", `func New(){_="select read_entries()"}`, nil},
		{"PostgreSQL function has no owner record", "alphastore", "store.go", `func New(){_="select pg_catalog.now()"}`, nil},
		{"declared reader", "audit", "audit.go", `func New(){_="select * from entries"}`, nil},
		{"other package of reader module", "otheraudit", "audit.go", `func New(){_="select * from entries"}`, []string{"place"}},
		{"declared reader cannot write", "audit", "audit.go", `func New(){_="delete from entries"}`, []string{"place", "owner"}},
		{"read CTE", "audit", "audit.go", `func New(){_="with ids as(select id from entries) select * from ids"}`, nil},
		{"writable CTE", "audit", "audit.go", `func New(){_="with ids as(delete from entries returning id) select * from ids"}`, []string{"place", "owner"}},
		{"import pgx", "api", "api.go", `import _ "github.com/jackc/pgx/v5"`, []string{"import"}},
		{"import pgx subpackage", "api", "api.go", `import _ "github.com/jackc/pgx/v5/pgxpool"`, []string{"import"}},
		{"multiple pgx imports count one file", "api", "api.go", `import _ "github.com/jackc/pgx/v5";import _ "github.com/jackc/pgx/v5/pgxpool"`, []string{"import"}},
		{"platform may import pgx", "platform", "api.go", `import _ "github.com/jackc/pgx/v5"`, nil},
		{"store may import pgx", "alphastore", "api.go", `import _ "github.com/jackc/pgx/v5"`, nil},
		{"test files excluded", "api", "api_test.go", `func New(){_="delete from entry_log"}`, nil},
		{"pgx CopyFrom target", "alphastore", "store.go", `import "context";import "github.com/jackc/pgx/v5";func New(ctx context.Context,tx pgx.Tx){tx.CopyFrom(ctx,pgx.Identifier{"public","entry_log"},nil,nil)}`, []string{"owner"}},
		{"pgx batch target", "alphastore", "store.go", `import "github.com/jackc/pgx/v5";func New(b *pgx.Batch){b.Queue("delete from entry_log")}`, []string{"owner"}},
		{"write batch lock wait target", "alphastore", "store.go", `import "github.com/sjawhar/envoy/internal/dispatch/store";func New(b *store.WriteBatch){b.QueueLockWait("lock","delete from entry_log")}`, []string{"owner"}},
		{"write batch lock wait own target", "alphastore", "store.go", `import "github.com/sjawhar/envoy/internal/dispatch/store";func New(b *store.WriteBatch){b.QueueLockWait("lock","delete from entries")}`, nil},
		{"batch lock wait helper target", "alphastore", "store.go", `import "github.com/jackc/pgx/v5";import "github.com/sjawhar/envoy/internal/dispatch/store";func New(b *pgx.Batch){store.QueueLockWait(b,"lock","delete from entry_log")}`, []string{"owner"}},
		{"batch exec helper SQL offset", "alphastore", "store.go", `import "github.com/jackc/pgx/v5";import "github.com/sjawhar/envoy/internal/dispatch/store";func New(b *pgx.Batch,sql string){store.QueueExec(b,"delete from entries",sql)}`, []string{"dynamic"}},
		{"method expression SQL offset", "alphastore", "store.go", `import "context";import "github.com/jackc/pgx/v5";func New(ctx context.Context,c *pgx.Conn){(*pgx.Conn).Prepare(c,ctx,"statement","delete from entry_log")}`, []string{"owner"}},
		{"interface method expression SQL offset", "alphastore", "store.go", `import "context";type runner interface{Exec(context.Context,string,...any)error};func New(ctx context.Context,r runner){runner.Exec(r,ctx,"delete from entry_log")}`, []string{"owner"}},
		{"method value dynamic", "alphastore", "store.go", `import "github.com/jackc/pgx/v5/pgxpool";func New(p *pgxpool.Pool){_ = p.Exec}`, []string{"dynamic"}},
		{"prepared statement name is not SQL", "alphastore", "store.go", `import "context";import "github.com/jackc/pgx/v5/pgconn";func New(ctx context.Context,c *pgconn.PgConn,name string){c.ExecPrepared(ctx,name,nil,nil,nil)}`, nil},
		{"prepared execution method value", "alphastore", "store.go", `import "github.com/jackc/pgx/v5/pgconn";func New(c *pgconn.PgConn){_ = c.ExecPrepared}`, nil},
		{"wire SQL", "api", "api.go", `import "context";import "github.com/jackc/pgx/v5/pgxpool";func New(ctx context.Context,p *pgxpool.Conn,sql string){p.Conn().PgConn().Exec(ctx,sql)}`, []string{"import", "place", "dynamic"}},
		{"ordinary prose not SQL", "api", "api.go", `func New(){_="could not select an issue";_="the values of a table"}`, nil},
		{"template for a helper", "api", "api.go", `func New(ids string){run(format("select id from entries where id in (%s)",ids))};func run(string){};func format(string,...any)string{return ""}`, []string{"place", "dynamic"}},
		{"template of a write", "alphastore", "store.go", `func New(ids string){run(format("delete from entry_log where id in (%s) returning id",ids))};func run(string){};func format(string,...any)string{return ""}`, []string{"dynamic"}},
		{"template with an open table", "alphastore", "store.go", `func New(table string){run(format("update %s set n=%d",table,1))};func run(string){};func format(string,...any)string{return ""}`, []string{"dynamic"}},
		{"template with an open clause", "alphastore", "store.go", `func New(where string){run(format("select e.id from entries e %s order by e.id",where))};func run(string){};func format(string,...any)string{return ""}`, []string{"dynamic"}},
		{"numbered parameter in a hole", "alphastore", "store.go", `func New(n int){run(format("select id from entries where id = $1 and n = $%d",n))};func run(string){};func format(string,...any)string{return ""}`, []string{"dynamic"}},
		{"subquery that the parser cannot place", "alphastore", "store.go", `func New(){run("(select id from entries)::text = " )};func run(string){}`, []string{"dynamic"}},
		{"named query with a comment", "alphastore", "store.go", `func New(where string){run("/* entries.read */ select id from entries where "+where)};func run(string){}`, []string{"dynamic"}},
		{"open assignment list", "alphastore", "store.go", `func New(sets string){run("update entries set"+sets)};func run(string){}`, []string{"dynamic"}},
		{"named hole", "alphastore", "store.go", `func New(id string){run(fill("select id from entries where id = {id} limit 1","{id}",id))};func run(string){};func fill(string,string,string)string{return ""}`, []string{"dynamic"}},
		{"text with an open end", "api", "api.go", `func New(where string){run("select id from entries where "+where)};func run(string){}`, []string{"place", "dynamic"}},
		{"open column list", "alphastore", "store.go", `func New(columns string){run("select id, "+columns+" from entries")};func run(string){}`, []string{"dynamic"}},
		{"open common table", "alphastore", "store.go", `func New(rows string){run("with picked as ("+rows+") select * from picked")};func run(string){}`, []string{"dynamic"}},
		{"open text literal", "alphastore", "store.go", `func New(id string){run("select id from entries where id = '"+id+"'")};func run(string){}`, []string{"dynamic"}},
		{"open drop", "alphastore", "store.go", `func New(table string){run("drop table "+table)};func run(string){}`, []string{"dynamic"}},
		{"open end in a watched call counts once", "alphastore", "store.go", `import "context";type runner interface{Exec(context.Context,string,...any)error};func New(ctx context.Context,r runner,where string){r.Exec(ctx,"select id from entries where "+where)}`, []string{"dynamic"}},
		{"whole statement in an open watched call", "alphastore", "store.go", `import "context";type runner interface{Exec(context.Context,string,...any)error};func New(ctx context.Context,r runner,more string){r.Exec(ctx,"delete from entry_log;"+more)}`, []string{"dynamic", "owner"}},
		{"lock for a helper", "api", "api.go", `func New(){run("lock table entries in share mode")};func run(string){}`, []string{"place"}},
		{"do block for a helper", "alphastore", "store.go", `func New(){run("do $$ begin delete from entry_log; end $$")};func run(string){}`, []string{"dynamic"}},
		{"error formats not SQL", "api", "api.go", `func New(){_="insert into %s: %w";_="copy the rows: %w";_="delete from %s where id = %d: %w"}`, nil},
		{"open prose not SQL", "api", "api.go", `func New(){_="Select each leg's tests from the graph, ";_="with --store, print one line";_="update the set of issues";_="select at most %d, got %d";_="lock it";_="ALTER SEQUENCE";_="Copy the revision from ";_="merge into the default branch";_="copy the block mentions of %s";_="drop table"}`, nil},
		{"SQL of BigQuery", "api", "api.go", "func New(table string){_=\"SELECT session, SUM(usd) FROM `\"+table+\"` GROUP BY session\"}", nil},
		{"SQL of the ClickHouse package", "internal/dispatch/telemetry", "reads.go", `func New(from, where string){_="SELECT project, minutes FROM "+from+" WHERE "+where;_="SELECT version FROM events.versions"}`, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			dir := "packages/envoy/" + test.dir
			name := filepath.Join(root, dir, test.file)
			file, err := parser.ParseFile(fset, name, "package "+filepath.Base(test.dir)+";"+test.source, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
			config := types.Config{Importer: imports}
			if _, err := config.Check("github.com/sjawhar/envoy/"+test.dir, fset, []*ast.File{file}, info); err != nil {
				t.Fatal(err)
			}
			set := scannerSet(t)
			scanner := New(root, set)
			result, err := scanner.Scan(fset, []*ast.File{file}, info)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, site := range result.Sites {
				got = append(got, site.Key.Rule)
				if !fs.ValidPath(site.Position.Filename) || site.Position.Line < 1 || site.Detail == "" {
					t.Errorf("incomplete site: %+v", site)
				}
				if site.Key.Rule == "owner" {
					fileOwner, _ := set.ModuleOf(site.Position.Filename)
					tableOwner := set.Records[site.Writes[0]].Owner
					if !strings.Contains(site.Detail, fileOwner) || !strings.Contains(site.Detail, tableOwner) {
						t.Errorf("owner refusal misses owners %q/%q: %+v", fileOwner, tableOwner, site)
					}
				}
			}
			slices.Sort(got)
			slices.Sort(test.want)
			if !slices.Equal(got, test.want) {
				t.Fatalf("rules=%v want=%v; sites=%+v", got, test.want, result.Sites)
			}
		})
	}
}
