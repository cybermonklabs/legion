package statementprepare

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqllint"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func migratedConnection(t *testing.T) *pgconn.PgConn {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" && os.Getenv(os.Getenv(storetest.DatabaseURLFromEnv)) == "" {
		t.Fatalf("%s must name a private PostgreSQL 18 test server", storetest.DatabaseURLEnv)
	}
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(connection.Release)
	var version int
	if err := connection.QueryRow(ctx, "select current_setting('server_version_num')::int").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version/10000 != 18 {
		t.Fatalf("statement preparation needs PostgreSQL 18, got %d", version)
	}
	t.Logf("private migrated database=%s PostgreSQL=%d", connection.Conn().Config().Database, version)
	return connection.Conn().PgConn()
}

func TestEveryStaticStatementPreparesOnTheMigratedSchema(t *testing.T) {
	inlineFixture(t)
	manifest := productionManifest(t)
	var static int
	for _, counts := range manifest.Counts() {
		static += counts.Static
	}
	if static == 0 {
		t.Fatal("the whole production inventory contains no static statement")
	}
	partition := Partition{Count: 1}
	if value := os.Getenv("SQLPREPARE_PARTITION"); value != "" {
		var err error
		partition, err = ParsePartition(value)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, assignment := range manifest.Assignments(partition.Count) {
		t.Logf("partition union module=%s partition=%d/%d static=%d unresolved=%d unsupported=%d", assignment.Module, assignment.Partition, partition.Count,
			assignment.Static, assignment.Unresolved, assignment.Unsupported)
	}
	selected, err := manifest.Select(partition)
	if err != nil {
		t.Fatal(err)
	}
	report := prepare(testwait.Context(t), migratedConnection(t), selected.Sites)
	for _, counts := range selected.Counts() {
		prepared := 0
		for _, site := range report.Prepared {
			if site.Module == counts.Module {
				prepared++
			}
		}
		t.Logf("module=%s expected=%d prepared=%d unresolved=%d unsupported=%d", counts.Module, counts.Static, prepared, counts.Unresolved, counts.Unsupported)
	}
	for _, site := range report.Expected {
		t.Logf("expected %s SQL=%q class=%q", SiteID(site), site.SQL, site.Class)
	}
	for _, site := range report.Prepared {
		t.Logf("prepared %s SQL=%q class=%q", SiteID(site), site.SQL, site.Class)
	}
	for _, site := range report.Deferred {
		t.Logf("%s %s detail=%s SQL=%q", site.Status, SiteID(site), site.Detail, site.SQL)
	}
	t.Logf("partition=%d/%d modules=%d expected=%d prepared=%d protocol_statements=%d whole_scope_static=%d", partition.Index, partition.Count,
		len(selected.Modules), len(report.Expected), len(report.Prepared), report.Statements, static)
	if err := report.Err(); err != nil {
		t.Fatal(err)
	}
}

func productionManifest(t *testing.T) *Manifest {
	t.Helper()
	if name := os.Getenv("SQLPREPARE_INVENTORY"); name != "" {
		file, err := os.Open(testcheckout.Runfile(name))
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		manifest, err := Decode(file)
		if err != nil {
			t.Fatal(err)
		}
		return manifest
	}
	if os.Getenv("TEST_SRCDIR") != "" || os.Getenv("SQLPREPARE_PARTITION") != "" {
		t.Fatal("SQLPREPARE_INVENTORY must name the shared whole-scope inventory action output")
	}
	root := testcheckout.RepositoryRoot(t)
	census, err := sqllint.Load(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := ManifestOf(census)
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func TestPreparationReportsADroppedColumnOutsideDelivery(t *testing.T) {
	connection := migratedConnection(t)
	ctx := testwait.Context(t)
	_, err := connection.Exec(ctx, "create table statement_prepare_outside_delivery (kept integer, removed_column integer); alter table statement_prepare_outside_delivery drop column removed_column").ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	site := fixtureSite("OutsideDeliveryDroppedColumn", "inline", "select removed_column from statement_prepare_outside_delivery", 9)
	report := prepare(ctx, connection, []sqlsites.StatementSite{site})
	if len(report.Prepared) != 0 || len(report.Failures) != 1 {
		t.Fatalf("report = %+v", report)
	}
	failure := report.Failures[0]
	if failure.SQLState != "42703" || failure.Position < 1 {
		t.Fatalf("PostgreSQL failure = %+v", failure)
	}
	var postgres *pgconn.PgError
	if !errors.As(failure.Cause, &postgres) || !strings.Contains(postgres.Message, "removed_column") {
		t.Fatalf("PostgreSQL did not identify the removed column: %v", failure.Cause)
	}
	for _, want := range []string{"issues", "issuestore/read.go:9", "OutsideDeliveryDroppedColumn", "removed_column", "42703"} {
		if err := report.Err(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("failure = %v; want %s", err, want)
		}
	}
}

func TestPreparationHandlesUtilitiesAndEveryStatementWithoutExecuting(t *testing.T) {
	connection := migratedConnection(t)
	ctx := testwait.Context(t)
	sites := []sqlsites.StatementSite{
		fixtureSite("Utilities", "inline", "set local statement_timeout = '1s'; begin; savepoint statement_prepare; rollback; listen statement_prepare; unlisten *", 1),
		fixtureSite("QuotedSemicolons", "declaration", "select ';'::text; select $$one;two$$::text; select $1::text", 2),
		fixtureSite("NoExecution", "declaration", "create table statement_prepare_must_not_exist (id integer)", 3),
		fixtureSite("DuplicateText", "inline", "select ';'::text", 4),
		fixtureSite("CopyUtility", "inline", "copy issues to stdout", 5),
	}
	report := prepare(ctx, connection, sites)
	if err := report.Err(); err != nil {
		t.Fatal(err)
	}
	if len(report.Prepared) != 5 || report.Statements != 12 {
		t.Fatalf("prepared=%d statements=%d; want 5 sites and 12 component statements", len(report.Prepared), report.Statements)
	}
	results, err := connection.Exec(ctx, "select to_regclass('public.statement_prepare_must_not_exist') is null, current_setting('statement_timeout') <> '1s'").ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || string(results[0].Rows[0][0]) != "t" || string(results[0].Rows[0][1]) != "t" {
		t.Fatalf("preparation executed a utility: %+v", results)
	}
	bad := fixtureSite("SecondStatementMissingColumn", "inline", "select 1; select missing_second_column from issues", 6)
	report = prepare(ctx, connection, []sqlsites.StatementSite{bad})
	if len(report.Prepared) != 0 || len(report.Failures) != 1 || report.Failures[0].Statement != 2 {
		t.Fatalf("partial site was counted as prepared: %+v", report)
	}
	if err := report.Err(); err == nil || !strings.Contains(err.Error(), "missing_second_column") {
		t.Fatalf("second-statement failure = %v", err)
	}
}

func TestPreparationBuildsDisposableTemporaryRelationsWithoutExecutingPersistentSQL(t *testing.T) {
	connection := migratedConnection(t)
	ctx := testwait.Context(t)
	if _, err := connection.Exec(ctx, "create table statement_prepare_persistent_rows (id bigint); create sequence statement_prepare_persistent_effects").ReadAll(); err != nil {
		t.Fatal(err)
	}
	temporary := fixtureSite("MakeTemporaryRows", "declaration", "create temporary table statement_prepare_temporary_rows (id integer, title text) on commit drop", 2)
	repeated := temporary
	repeated.Kind, repeated.Position.Line, repeated.Position.Offset = "execution", 3, 60
	sites := []sqlsites.StatementSite{
		fixtureSite("ReadTemporaryRows", "inline", "select id, title from pg_temp.statement_prepare_temporary_rows", 1),
		temporary,
		repeated,
		fixtureSite("PersistentDDL", "inline", "create table statement_prepare_persistent_ddl as select nextval('statement_prepare_persistent_effects') as id", 4),
		fixtureSite("PersistentDML", "inline", "insert into statement_prepare_persistent_rows values (nextval('statement_prepare_persistent_effects'))", 5),
		fixtureSite("TemporaryAndPersistentComponents", "inline", "create temporary table statement_prepare_second_temporary_rows (id bigint) on commit drop; insert into statement_prepare_persistent_rows values (nextval('statement_prepare_persistent_effects'))", 8),
	}
	report := prepare(ctx, connection, sites)
	if err := report.Err(); err != nil {
		t.Fatal(err)
	}
	if len(report.Prepared) != 6 || report.Statements != 7 {
		t.Fatalf("temporary setup lost an original preparation site: %+v", report)
	}
	results, err := connection.Exec(ctx, `select to_regclass('pg_temp.statement_prepare_temporary_rows') is null,
		to_regclass('pg_temp.statement_prepare_second_temporary_rows') is null,
		to_regclass('public.statement_prepare_persistent_ddl') is null,
		not exists (select from statement_prepare_persistent_rows),
		not is_called from statement_prepare_persistent_effects`).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 5 {
		t.Fatalf("temporary setup verification = %+v", results)
	}
	for _, value := range results[0].Rows[0] {
		if string(value) != "t" {
			t.Fatalf("temporary setup persisted a relation or executed persistent SQL: %+v", results)
		}
	}
	report = prepare(ctx, connection, []sqlsites.StatementSite{
		temporary,
		fixtureSite("MissingTemporaryColumn", "inline", "select missing_temporary_column from pg_temp.statement_prepare_temporary_rows", 6),
		fixtureSite("ReadAfterFailedPreparation", "inline", "select title from pg_temp.statement_prepare_temporary_rows", 7),
	})
	if len(report.Failures) != 1 || len(report.Prepared) != 2 ||
		!strings.Contains(report.Failures[0].Error(), "MissingTemporaryColumn") || report.Failures[0].SQLState != "42703" {
		t.Fatalf("temporary setup hid a preparation error or stopped later sites: %+v", report)
	}
}

func TestPreparationReportsDynamicAndUnsupportedSitesSeparately(t *testing.T) {
	connection := migratedConnection(t)
	dynamic := fixtureSite("DynamicRead", "execution", "", 1)
	dynamic.Status, dynamic.Detail = "unresolved", "SQL is assembled at runtime"
	unsupported := fixtureSite("CopyRows", "execution", "", 2)
	unsupported.Status, unsupported.Detail = "unsupported", "CopyFrom supplies a relation identifier"
	valid := fixtureSite("StaticRead", "inline", "select 1", 3)
	report := prepare(testwait.Context(t), connection, []sqlsites.StatementSite{dynamic, valid, unsupported})
	if err := report.Err(); err != nil {
		t.Fatal(err)
	}
	if len(report.Expected) != 1 || len(report.Prepared) != 1 || !slices.Equal(report.Deferred, []sqlsites.StatementSite{dynamic, unsupported}) {
		t.Fatalf("report = %+v", report)
	}
}

func inlineFixture(t *testing.T) []sqlsites.StatementSite {
	t.Helper()
	const filename = "packages/envoy/issuestore/read.go"
	const source = "package issuestore\nimport \"github.com/jackc/pgx/v5\"\nconst PackageRead = \"select 1\"\nfunc InlineRead(batch *pgx.Batch) { batch.Queue(\"select 2\") }\n"
	root := t.TempDir()
	set, err := tables.ReadModules(fstest.MapFS{
		".dispatch/architecture/dispatch-server.md": {Data: []byte("---\ntitle: Dispatch\n---\n")},
		".dispatch/architecture/dispatch-issues.md": {Data: []byte("---\ntitle: Issues\nparent: dispatch-server\npaths: [packages/envoy/issuestore]\n---\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filepath.Join(root, filename), source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	var imports types.Importer
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		manifest := os.Getenv("SQLPREPARE_EXPORTS")
		if manifest == "" {
			t.Fatal("SQLPREPARE_EXPORTS must name the declared compiler exports for the inline extraction control")
		}
		imports, err = sqlsites.ExportImporter(srcdir, manifest, fset)
	} else {
		imports, err = sqlsites.GoImporter(t.Context(), ".", fset, "github.com/jackc/pgx/v5")
	}
	if err != nil {
		t.Fatal(err)
	}
	config := types.Config{Importer: imports}
	if _, err := config.Check("github.com/sjawhar/envoy/issuestore", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	result, err := sqlsites.New(root, set).Scan(fset, []*ast.File{file}, info)
	if err != nil {
		t.Fatal(err)
	}
	inline := slices.IndexFunc(result.Inventory, func(site sqlsites.StatementSite) bool {
		return site.Kind == "inline" && site.Module == "issues" && site.Holder.Name == "InlineRead" && site.SQL == "select 2" && site.Position.Filename == filename && site.Position.Line == 4
	})
	if inline < 0 {
		t.Fatalf("expected inline site issues %s:4 InlineRead was not extracted: %+v", filename, result.Inventory)
	}
	if !slices.ContainsFunc(result.Inventory, func(site sqlsites.StatementSite) bool {
		return site.Kind == "declaration" && site.Holder.Name == "PackageRead" && site.SQL == "select 1"
	}) {
		t.Fatalf("the package constant was not extracted: %+v", result.Inventory)
	}
	return result.Inventory
}

func TestPreparationRefusesSkippedInlineExtraction(t *testing.T) {
	const filename = "packages/envoy/issuestore/read.go"
	inventory := inlineFixture(t)
	report := prepare(testwait.Context(t), migratedConnection(t), inventory)
	if err := report.Err(); err != nil {
		t.Fatal(err)
	}
	report.Prepared = slices.DeleteFunc(slices.Clone(report.Prepared), func(site sqlsites.StatementSite) bool { return site.Kind == "inline" })
	if err := report.Err(); err == nil || !strings.Contains(err.Error(), "InlineRead") || !strings.Contains(err.Error(), path.Base(filename)+":4") {
		t.Fatalf("skipped inline extraction/preparation = %v; want InlineRead at %s:4", err, filename)
	}
}
