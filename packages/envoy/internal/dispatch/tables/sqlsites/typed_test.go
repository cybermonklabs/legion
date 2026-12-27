package sqlsites

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type typedFixture struct {
	fset    *token.FileSet
	imports types.Importer
}

func newTypedFixture(t *testing.T) typedFixture {
	t.Helper()
	fset := token.NewFileSet()
	return typedFixture{fset: fset, imports: fixtureImporter(t, fset)}
}

func (fixture typedFixture) scan(t *testing.T, source string) ScanResult {
	t.Helper()
	return fixture.scanPackage(t, "github.com/sjawhar/envoy/alphastore", "alphastore", source)
}

func (fixture typedFixture) scanPackage(t *testing.T, pkgPath, pkgName, source string) ScanResult {
	t.Helper()
	file, err := parser.ParseFile(fixture.fset, "/fixture/packages/envoy/alphastore/store.go", "package "+pkgName+"\n"+source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	config := types.Config{Importer: fixture.imports}
	if _, err := config.Check(pkgPath, fixture.fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	result, err := New("/fixture", scannerSet(t), "untyped").Scan(fixture.fset, []*ast.File{file}, info)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestSQLOwnerRefusesABareStatementInsideAStore(t *testing.T) {
	fixture := newTypedFixture(t)
	result := fixture.scan(t, `import "context"
import "github.com/jackc/pgx/v5"
func Write(ctx context.Context, tx pgx.Tx) { tx.Exec(ctx, "delete from entries") }`)
	if !slices.ContainsFunc(result.Sites, func(site Site) bool {
		return site.Key.Rule == "untyped" && site.Key.Name == "Write" && site.Position.Line == 4
	}) {
		t.Fatalf("bare SQL execution passed: %+v", result.Sites)
	}
}

func TestSQLOwnerPassesATypedStatementInsideAStore(t *testing.T) {
	fixture := newTypedFixture(t)
	result := fixture.scan(t, `import "context"
import "github.com/jackc/pgx/v5"
import "github.com/sjawhar/envoy/internal/dispatch/store"
var remove = store.NewStatement("alpha.remove", "delete from entries", store.Write)
func Write(ctx context.Context, tx pgx.Tx) { remove.Exec(ctx, tx) }`)
	if len(result.Sites) != 0 {
		t.Fatalf("typed statement refused: %+v", result.Sites)
	}
	if len(result.Inventory) != 2 {
		t.Fatalf("inventory=%+v; want declaration and execution", result.Inventory)
	}
	for _, site := range result.Inventory {
		if site.Name != "alpha.remove" || site.SQL != "delete from entries" || site.Class != "2" || site.Status != "static" || site.Module != "alpha" {
			t.Fatalf("incomplete statement: %+v", site)
		}
	}
	result = fixture.scan(t, `import "context"
import "github.com/jackc/pgx/v5"
import "github.com/sjawhar/envoy/internal/dispatch/store"
type declared = store.Statement
var remove declared = store.NewStatement("alpha.remove", "delete from entries", store.Write)
var alias = remove
func Write(ctx context.Context, tx pgx.Tx) {
 (declared).Exec(alias, ctx, tx)
 var batch store.Batch
 batch.Queue(remove)
 batch.Send(ctx, tx)
}`)
	if len(result.Sites) != 0 || len(result.Inventory) != 4 {
		t.Fatalf("typed aliases/batch: sites=%+v inventory=%+v", result.Sites, result.Inventory)
	}
}

func TestSQLOwnerJudgesATypedPoolEntryByItsDeclaration(t *testing.T) {
	fixture := newTypedFixture(t)
	const declared = `import "context"
import "github.com/jackc/pgx/v5"
import "github.com/sjawhar/envoy/internal/dispatch/store"
var _ pgx.Rows
var remove = store.NewStatement("alpha.remove", "delete from entries", store.Write)
var hold = store.NewStatement("alpha.hold", "select pg_advisory_xact_lock(1)", store.Lock)
type entries interface { ExecStatement(context.Context, store.Statement, ...any) (int, error) }
type wider struct { *store.Pool }
type lookalike struct {}
func (lookalike) ExecStatement(context.Context, store.Statement, ...any) {}
`
	for _, test := range []struct {
		name, body, refused string
		executions          int
	}{
		{"each entry", `func Use(ctx context.Context, db *store.Pool) {
 db.ExecStatement(ctx, remove); db.QueryStatement(ctx, remove); db.QueryRowStatement(ctx, remove); db.ExecLockWaitStatement(ctx, hold)
}`, "", 4},
		{"an interface", `func Use(ctx context.Context, db entries) { db.ExecStatement(ctx, remove) }`, "", 1},
		{"a promoted method", `func Use(ctx context.Context, db wider) { db.ExecStatement(ctx, remove) }`, "", 1},
		{"a method expression", `func Use(ctx context.Context, db *store.Pool) { (*store.Pool).ExecStatement(db, ctx, remove) }`, "", 1},
		{"a method value", `func Use(ctx context.Context, db *store.Pool) { run := db.ExecStatement; run(ctx, remove) }`, "SQL method value", 1},
		{"a parameter's statement", `func Use(ctx context.Context, db *store.Pool, statement store.Statement) { db.ExecStatement(ctx, statement) }`, "no package-level declaration", 1},
		{"a statement built in place", `func Use(ctx context.Context, db *store.Pool) { db.ExecStatement(ctx, store.NewStatement("alpha.local", "delete from entries", store.Write)) }`, "package-level declaration", 1},
		{"the pool's own call", `func Use(ctx context.Context, db *store.Pool) { db.Exec(ctx, remove.SQL()) }`, "raw SQL execution", 1},
		{"the pool's raw batch", `func Use(ctx context.Context, db *store.Pool, batch *pgx.Batch) { db.SendBatch(ctx, batch) }`, "raw batch execution", 1},
		{"a raw batch in a typed one", `func Use(ctx context.Context, tx pgx.Tx, raw *pgx.Batch) { var batch store.Batch; batch.Include(raw); batch.Send(ctx, tx) }`, "raw batch execution", 1},
		{"raw SQL in an argument", `func Use(ctx context.Context, db *store.Pool) { db.ExecStatement(ctx, remove, db.QueryRow(ctx, remove.SQL())) }`, "raw SQL execution", 2},
		{"an unrelated method", `func Use(ctx context.Context, db lookalike) { db.ExecStatement(ctx, remove) }`, "", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := fixture.scan(t, declared+test.body)
			var details []string
			executions := 0
			for _, site := range result.Sites {
				if site.Key.Rule == "untyped" {
					details = append(details, site.Detail)
				}
			}
			for _, site := range result.Inventory {
				if site.Kind == "execution" {
					executions++
				}
			}
			if test.refused == "" && len(details) != 0 || test.refused != "" && !slices.ContainsFunc(details, func(detail string) bool { return strings.Contains(detail, test.refused) }) {
				t.Fatalf("untyped findings = %q, want %q", details, test.refused)
			}
			if executions != test.executions {
				t.Fatalf("the inventory holds %d executions, want %d: %+v", executions, test.executions, result.Inventory)
			}
		})
	}
}

func TestARawBatchInATypedOneCountsOnlyItsSend(t *testing.T) {
	fixture := newTypedFixture(t)
	const header = `import "context"
import "github.com/jackc/pgx/v5"
import "github.com/sjawhar/envoy/internal/dispatch/store"
var _ store.Batch
`
	direct := fixture.scan(t, header+`func Use(ctx context.Context, tx pgx.Tx, raw *pgx.Batch) { tx.SendBatch(ctx, raw) }`)
	included := fixture.scan(t, header+`func Use(ctx context.Context, tx pgx.Tx, raw *pgx.Batch) { var batch store.Batch; batch.Include(raw); batch.Send(ctx, tx) }`)
	if direct.SQLSites != 1 || included.SQLSites != direct.SQLSites {
		t.Fatalf("a batch sent directly counts %d sites and the same batch in a typed one %d, want 1 each", direct.SQLSites, included.SQLSites)
	}
}

func TestAFragmentCannotNameAWriteTarget(t *testing.T) {
	fixture := newTypedFixture(t)
	for _, test := range []struct {
		name, sql, fragment string
		refused             bool
	}{
		{"target", "delete from {{target}}", "entries", true},
		{"qualified target", "delete from public.{{target}}", "entries", true},
		{"spaced qualified target", "delete from public . {{target}}", "entries", true},
		{"commented qualified target", "delete from public./*target*/{{target}}", "entries", true},
		{"quoted target", "delete from \"{{target}}\"", "entries", true},
		{"writable CTE", "with gone as (delete from {{target}} returning *) select * from gone", "entries", true},
		{"partial target", "delete from ent{{target}}", "ries", true},
		{"drop target", "drop table {{target}}", "entries", true},
		{"predicate", "delete from entries where {{target}}", "id = $1", false},
		{"projection", "select {{target}} from entries", "id", false},
		{"repeated predicate", "select * from entries where ({{target}}) and ({{target}})", "id = $1", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := "import \"github.com/sjawhar/envoy/internal/dispatch/store\"\nvar part = store.NewFragment(\"target\", " + strconv.Quote(test.fragment) + ")\nvar statement = store.NewStatement(\"alpha.fragment\", " + strconv.Quote(test.sql) + ", store.Write).Compose(part)"
			result := fixture.scan(t, source)
			refused := slices.ContainsFunc(result.Sites, func(site Site) bool {
				return site.Key.Rule == "untyped" && strings.Contains(site.Detail, "write target")
			})
			if refused != test.refused || !test.refused && len(result.Sites) != 0 {
				t.Fatalf("refused=%v want=%v: %+v", refused, test.refused, result.Sites)
			}
			if len(result.Inventory) != 1 || result.Inventory[0].Status != "static" || strings.Contains(result.Inventory[0].SQL, "{{") {
				t.Fatalf("composition inventory=%+v", result.Inventory)
			}
		})
	}
}

func TestStatementInventoryKeepsDeclarationsAndEveryExecution(t *testing.T) {
	fixture := newTypedFixture(t)
	result := fixture.scan(t, `import "context"
import "github.com/jackc/pgx/v5"
const query = "select 1"
func Read(ctx context.Context, tx pgx.Tx, dynamic string) {
 tx.Query(ctx, query)
 tx.Query(ctx, "select 1")
 tx.Query(ctx, "select "+"1")
 tx.Query(ctx, dynamic)
}`)
	if len(result.Inventory) != 5 {
		t.Fatalf("inventory lost sites: %+v", result.Inventory)
	}
	kinds, unresolved := map[string]int{}, 0
	positions := map[token.Position]bool{}
	for _, site := range result.Inventory {
		kinds[site.Kind]++
		if positions[site.Position] || site.Position.Offset < 1 {
			t.Fatalf("duplicate or incomplete exact position: %+v", site)
		}
		positions[site.Position] = true
		if site.Status == "unresolved" {
			unresolved++
		} else if site.SQL != "select 1" || site.Status != "static" {
			t.Fatalf("unexpected static site: %+v", site)
		}
	}
	if kinds["declaration"] != 1 || kinds["inline"] != 2 || kinds["execution"] != 2 || unresolved != 1 {
		t.Fatalf("kinds=%v unresolved=%d", kinds, unresolved)
	}
}

func TestTypedDeclarationsRequireRealIdentityAndPackageScope(t *testing.T) {
	fixture := newTypedFixture(t)
	for _, source := range []string{
		`import "context"; import "github.com/jackc/pgx/v5"; import "github.com/sjawhar/envoy/internal/dispatch/store"; func Write(ctx context.Context, tx pgx.Tx) { store.NewStatement("local", "delete from entries", store.Write).Exec(ctx,tx) }`,
		`import "context"; import "github.com/jackc/pgx/v5"; import "github.com/sjawhar/envoy/internal/dispatch/store"; func Write(ctx context.Context, tx pgx.Tx) { statement := store.NewStatement("local", "delete from entries", store.Write); statement.Exec(ctx,tx) }`,
		`import "context"; import "github.com/jackc/pgx/v5"; import "github.com/sjawhar/envoy/internal/dispatch/store"; func fake() store.Statement { return store.Statement{} }; var statement = fake(); func Write(ctx context.Context, tx pgx.Tx) { statement.Exec(ctx,tx) }`,
		`import "context"; import "github.com/jackc/pgx/v5"; import "github.com/sjawhar/envoy/internal/dispatch/store"; var statement = store.NewStatement("changed","delete from entries",store.Write); func Change() { statement=store.NewStatement("other","select 1",store.Read) }; func Write(ctx context.Context,tx pgx.Tx) { statement.Exec(ctx,tx) }`,
	} {
		result := fixture.scan(t, source)
		if !slices.ContainsFunc(result.Sites, func(site Site) bool { return site.Key.Rule == "untyped" }) {
			t.Fatalf("undeclared typed execution passed: %+v", result)
		}
	}
}

func TestTypedDeclarationsReuseConstantSQLAndComposeTemplates(t *testing.T) {
	fixture := newTypedFixture(t)
	result := fixture.scan(t, `import "context"
import "github.com/jackc/pgx/v5"
import "github.com/sjawhar/envoy/internal/dispatch/store"
const query = "select * from entries"
const alias = query
var read = store.NewStatement("read", alias, store.Read)
var template = store.NewStatement("filtered", "select * from entries where {{filter}}", store.Read)
var filter = store.NewFragment("filter", "id = $1")
var filtered = template.Compose(filter)
func Read(ctx context.Context, tx pgx.Tx) { read.Query(ctx,tx); filtered.Query(ctx,tx,1) }`)
	if len(result.Sites) != 0 {
		t.Fatalf("constant declarations/templates refused: %+v", result.Sites)
	}
	if !slices.ContainsFunc(result.Inventory, func(site StatementSite) bool {
		return site.Holder.Name == "template" && site.Status == "unresolved" && site.Detail != ""
	}) || !slices.ContainsFunc(result.Inventory, func(site StatementSite) bool {
		return site.Holder.Name == "filtered" && site.SQL == "select * from entries where id = $1" && site.Status == "static"
	}) {
		t.Fatalf("incomplete template inventory: %+v", result.Inventory)
	}
	result = fixture.scan(t, `import "context"
import "github.com/jackc/pgx/v5"
import "github.com/sjawhar/envoy/internal/dispatch/store"
const query = "select * from entries"
var read = store.NewStatement("read", query, store.Read)
func Read(ctx context.Context,tx pgx.Tx) { tx.Query(ctx,query) }`)
	if !slices.ContainsFunc(result.Sites, func(site Site) bool { return site.Key.Rule == "untyped" && site.Key.Name == "Read" }) {
		t.Fatalf("consumed SQL constant bypassed raw execution rule: %+v", result.Sites)
	}
}

func TestInventorySeparatesSQLPiecesFromCompleteExecutionText(t *testing.T) {
	fixture := newTypedFixture(t)
	result := fixture.scan(t, `import "context"
import "github.com/jackc/pgx/v5"
import "github.com/sjawhar/envoy/internal/dispatch/store"
const piece = "select * from listed"
var read = store.NewStatement("withCTE", "with listed as (select 1) "+piece, store.Read)
var malformed = store.NewStatement("malformed", "select from where", store.Read)
func Raw(ctx context.Context,tx pgx.Tx) { tx.Query(ctx,piece) }`)
	for _, test := range []struct {
		holder, kind, status string
	}{
		{"piece", "declaration", "unsupported"},
		{"read", "declaration", "static"},
		{"malformed", "declaration", "static"},
		{"Raw", "execution", "static"},
	} {
		if !slices.ContainsFunc(result.Inventory, func(site StatementSite) bool {
			return site.Holder.Name == test.holder && site.Kind == test.kind && site.Status == test.status
		}) {
			t.Errorf("missing %+v in inventory %+v", test, result.Inventory)
		}
	}
}

func TestTypedForwardingKeepsNestedSQLAndFixedDeclarations(t *testing.T) {
	fixture := newTypedFixture(t)
	result := fixture.scanPackage(t, storePath, "store", `import "context"
import "github.com/jackc/pgx/v5"
type Statement struct { sql string }
func NewStatement(name,sql string,class int) Statement { return Statement{sql:sql} }
var timeout = NewStatement("timeout", "select 1", 0)
type WriteBatch struct{}
func (*WriteBatch) Queue(what,sql string,args ...any) {}
func (s Statement) QueueWrite(batch *WriteBatch,what string,args ...any) { batch.Queue(what,s.sql,args...) }
type Batch struct { batch pgx.Batch }
func (b *Batch) Queue(statement Statement,args ...any) { b.batch.Queue(statement.sql,args...) }
func (s Statement) Exec(ctx context.Context,tx pgx.Tx,args ...any) {}
func (s Statement) ExecLockWait(ctx context.Context,tx pgx.Tx,args ...any) { s.ExecLockWaitTag(ctx,tx,args...) }
func (s Statement) ExecLockWaitTag(ctx context.Context,tx pgx.Tx,args ...any) { var batch Batch; batch.Queue(timeout); batch.Queue(s,args...); tx.Exec(ctx,"select 2") }
func (s Statement) QueueLockWait(batch *Batch,what string,args ...any) { batch.Queue(s,args...) }
func (s Statement) QueueWriteLockWait(batch *WriteBatch,what string,args ...any) { s.QueueWrite(batch,what,args...) }
func unrelated(ctx context.Context,tx pgx.Tx,statement Statement) { statement.Exec(ctx,tx) }
`)
	if len(result.Inventory) != 4 {
		t.Fatalf("forwarding dropped fixed/nested sites or added parameter sites: %+v", result.Inventory)
	}
	for _, site := range result.Sites {
		if site.Key.Name != "Statement.ExecLockWaitTag" && site.Key.Name != "unrelated" {
			t.Errorf("declaration plumbing produced a diagnostic: %+v", site)
		}
	}
	for _, holder := range []string{"Statement.ExecLockWaitTag", "unrelated"} {
		if !slices.ContainsFunc(result.Sites, func(site Site) bool { return site.Key.Name == holder && site.Key.Rule == "untyped" }) {
			t.Errorf("nested SQL or arbitrary parameter was admitted: %s: %+v", holder, result.Sites)
		}
	}
}

func TestInventoryTracksStringConstructionProvenance(t *testing.T) {
	fixture := newTypedFixture(t)
	result := fixture.scan(t, `import "context"
import "strings"
import "github.com/jackc/pgx/v5"
const piece = "select * from listed"
const complete = "with listed as (select 1) "+piece
type term struct { count string }
func Counts() string {
 terms := []term{{count:"(select count(*) from listed)"}}
 var counts []string
 for _, each := range terms { counts=append(counts,each.count) }
 return "with listed as (select 1) select "+strings.Join(counts,",")
}
type guard struct { statements []string }
var guards = []guard{{statements:[]string{"select schema_only_refusal()"}}}
func Matches(source string) bool {
 for _, each := range guards {
  for _, prefix := range each.statements { if strings.HasPrefix(source,prefix) { return true } }
 }
 return false
}
func Build(tail string) string { return "select * from listed "+tail }
func Prose(value string) string { return "could not select an issue "+value }
func Raw(ctx context.Context,tx pgx.Tx) {
 tx.Query(ctx,piece)
 tx.Query(ctx,"select from where")
 tx.Query(ctx,"select schema_only_refusal()")
}`)
	for _, test := range []struct {
		holder, kind, status, sql string
	}{
		{"piece", "declaration", "unsupported", "select * from listed"},
		{"complete", "declaration", "static", "with listed as (select 1) select * from listed"},
		{"Counts", "inline", "unsupported", "(select count(*) from listed)"},
		{"guards", "declaration", "unsupported", "select schema_only_refusal()"},
		{"Build", "inline", "unresolved", "select * from listed {{tail}}"},
		{"Raw", "execution", "static", "select * from listed"},
		{"Raw", "inline", "static", "select from where"},
		{"Raw", "inline", "static", "select schema_only_refusal()"},
	} {
		if !slices.ContainsFunc(result.Inventory, func(site StatementSite) bool {
			return site.Holder.Name == test.holder && site.Kind == test.kind && site.Status == test.status && site.SQL == test.sql
		}) {
			t.Errorf("missing %+v in inventory %+v", test, result.Inventory)
		}
	}
	for _, site := range result.Inventory {
		if site.Holder.Name == "Prose" {
			t.Errorf("ordinary prose entered SQL inventory: %+v", site)
		}
	}
}

func TestInventorySeparatesSQLBuildersFromStringConsumers(t *testing.T) {
	fixture := newTypedFixture(t)
	result := fixture.scan(t, `import "context"
import "strings"
import "github.com/jackc/pgx/v5"
type reading struct { query string }
func figure(ctx context.Context,tx pgx.Tx,query string) string {
 var result string
 tx.QueryRow(ctx,query).Scan(&result)
 return result
}
func Held(ctx context.Context,tx pgx.Tx) {
 readings:=[]reading{{query:"select count(*) from entries"}}
 for _,item:=range readings { _=figure(ctx,tx,item.query) }
}
func ReturnedConsumer(ctx context.Context,tx pgx.Tx) string {
 return figure(ctx,tx,"select sum(id) from entries")
}
func ReturnedClosure(ctx context.Context,tx pgx.Tx) func() string {
 return func() string { return figure(ctx,tx,"select max(id) from entries") }
}
func Pieces() string {
 readings:=[]reading{{query:"(select count(*) from listed)"}}
 var counts []string
 for _,item:=range readings { counts=append(counts,item.query) }
 return "with listed as (select 1) select "+strings.Join(counts,",")
}
func Correlated(ctx context.Context) string {
 if ctx!=nil { return "(select count(*) from "+strings.TrimSpace("listed")+")" }
 return "(select "+"a.id)"
}
func Embed(ctx context.Context) string { return "select "+Correlated(ctx)+" from entries a" }
func extend(query string) string { return "with listed as (select 1) "+query }
func LocalCall() string { return extend("select * from listed") }
`)
	for _, test := range []struct {
		holder, status, sql string
	}{
		{"Held", "static", "select count(*) from entries"},
		{"ReturnedConsumer", "static", "select sum(id) from entries"},
		{"ReturnedClosure", "static", "select max(id) from entries"},
		{"Pieces", "unsupported", "(select count(*) from listed)"},
		{"Correlated", "unsupported", "(select a.id)"},
		{"LocalCall", "unsupported", "select * from listed"},
	} {
		if !slices.ContainsFunc(result.Inventory, func(site StatementSite) bool {
			return site.Holder.Name == test.holder && site.Status == test.status && site.SQL == test.sql
		}) {
			t.Errorf("missing %+v in inventory %+v", test, result.Inventory)
		}
	}
}

func TestInventoryFollowsCompositeAndCallbackConstruction(t *testing.T) {
	fixture := newTypedFixture(t)
	result := fixture.scan(t, `import "context"
import "strings"
import "github.com/jackc/pgx/v5"
const arm = "select id from listed"
var arms = [...]string{arm+" where id > 0",arm+" where id < 0"}
func join(choices [2]string) string {
 var selected []string
 for _,choice:=range choices { selected=append(selected,choice) }
 return strings.Join(selected," union all ")
}
func Arrays() string { selected:=arms; return "with listed as (select 1 as id) "+join(selected) }
type census struct { walk string }
var plan=census{walk:"select id from walked"}
func (c census) with() string { return "with walked as (select 1 as id) "+c.walk }
func generic[T any](c census) string { return c.with() }
func Generic() string { return generic[int](plan) }
func replace(source string,values ...string) string {
 return strings.NewReplacer("$1",values[0],"$2",values[1]).Replace(source)
}
func Replacements() string {
 replacement:="(select id from replacements)"
 other:="(select max(id) from replacements)"
 return "select "+replace("$1",replacement,other)
}
type visibility func(string) string
func (v visibility) of(address string) string { return v(address) }
func makeVisibility() visibility { return func(address string) string { return "exists(select from entries where id="+address+")" } }
func Callback() string {
 visible:=makeVisibility()
 wrap:=func(test string) string { return "case when true then "+test+" else false end" }
 address:="(select own.id from entries own where own.id = parent.id)"
 return "select "+wrap(visible.of(address))
}
func Consumer(ctx context.Context,tx pgx.Tx,query string) string { var value string; tx.QueryRow(ctx,query).Scan(&value); return value }
func Complete(ctx context.Context,tx pgx.Tx) string { return Consumer(ctx,tx,"select count(*) from entries") }
`)
	for _, test := range []struct{ holder, sql, status string }{
		{"arms", "select id from listed where id > 0", "unsupported"},
		{"arms", "select id from listed where id < 0", "unsupported"},
		{"plan", "select id from walked", "unsupported"},
		{"Replacements", "(select id from replacements)", "unsupported"},
		{"Replacements", "(select max(id) from replacements)", "unsupported"},
		{"Callback", "(select own.id from entries own where own.id = parent.id)", "unsupported"},
		{"Complete", "select count(*) from entries", "static"},
	} {
		if !slices.ContainsFunc(result.Inventory, func(site StatementSite) bool {
			return site.Holder.Name == test.holder && site.SQL == test.sql && site.Status == test.status
		}) {
			t.Errorf("missing %+v in inventory %+v", test, result.Inventory)
		}
	}
}
