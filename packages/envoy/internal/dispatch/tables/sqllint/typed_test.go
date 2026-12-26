package sqllint

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
)

func TestBaselineInitAddsANewRuleAndRefusesAnExistingOne(t *testing.T) {
	root, _ := setupFixtureRepo(t)
	loader := fixtureLoader(testExports(t, token.NewFileSet()))
	var output bytes.Buffer
	if err := run([]string{"-baseline-init", "untyped", "-root", root}, &output, &output, loader); err != nil {
		t.Fatal(err)
	}
	head, err := readLists(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	key := tables.BaselineKey{Rule: "untyped", Holder: tables.Holder{Kind: "func", Name: "StoreOK"}}
	if !head.rules["untyped"] || head.files["alphastore.txt"][key].Sites != 1 {
		t.Fatalf("initialization missed existing statement: %+v", head)
	}
	if err := run([]string{"-check", "-root", root}, &output, &output, loader); err != nil {
		t.Fatalf("initialized census failed: %v\n%s", err, output.String())
	}
	if err := run([]string{"-baseline-init", "untyped", "-root", root}, &output, &output, loader); err == nil || !strings.Contains(err.Error(), "already initialized") {
		t.Fatalf("second initialization=%v", err)
	}
	writeFile(t, root, "packages/envoy/internal/dispatch/alphastore/store.go", "package alphastore\nfunc StoreOK() { _ = \"select 1\"; _ = \"select 2\" }\n")
	if err := run([]string{"-check", "-root", root}, &output, &output, loader); err == nil {
		t.Fatal("new untyped site passed")
	}
	if err := run([]string{"-baseline-write", "-root", root}, &output, &output, loader); err == nil || !strings.Contains(err.Error(), "untyped") {
		t.Fatalf("baseline-write admitted a new untyped site: %v", err)
	}
	files := filepath.Join(t.TempDir(), "files.txt")
	if err := os.WriteFile(files, []byte("packages/envoy/internal/dispatch/alphastore/store.go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"-baseline-add-files", files, "-pull-request", "42", "-root", root}, &output, &output, loader); err == nil || !strings.Contains(err.Error(), "untyped") {
		t.Fatalf("age exemption=%v", err)
	}
}

func TestTheBaselineOnlyShrinks(t *testing.T) {
	root, _ := setupFixtureRepo(t)
	loader := fixtureLoader(testExports(t, token.NewFileSet()))
	var output bytes.Buffer
	if err := run([]string{"-baseline-init", "untyped", "-root", root}, &output, &output, loader); err != nil {
		t.Fatal(err)
	}
	initial, err := readLists(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	b := &base{lists: initial, owners: map[string]string{"entries": "alpha"}, blobs: map[string]string{}}
	const store = "packages/envoy/internal/dispatch/alphastore/store.go"
	writeFile(t, root, store, "package alphastore\nfunc StoreOK() {}\n")
	if err := run([]string{"-baseline", "-root", root}, &output, &output, loader); err != nil {
		t.Fatal(err)
	}
	if refusals := judgeFixture(t, root, b, nil, loader); len(refusals) != 0 {
		t.Fatalf("shrinking baseline refused: %v", refusals)
	}
	shrunk, err := readLists(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	b.lists = shrunk
	writeFile(t, root, store, "package alphastore\nfunc StoreOK() { _ = \"select 1\" }\n")
	writeFile(t, root, tables.BaselineDir+"/alphastore.txt", "untyped func StoreOK sites=1 writes= pr=42\n")
	refusals := judgeFixture(t, root, b, []int{42}, loader)
	if !slices.ContainsFunc(refusals, func(refusal string) bool {
		return strings.Contains(refusal, "untyped") && strings.Contains(refusal, "base")
	}) {
		t.Fatalf("new exemption admitted after shrinking: %v", refusals)
	}
}

func TestUntypedRuleStartsOnlyAfterInitialization(t *testing.T) {
	root, _ := setupFixtureRepo(t)
	loader := fixtureLoader(testExports(t, token.NewFileSet()))
	var output bytes.Buffer
	if err := run([]string{"-check", "-root", root}, &output, &output, loader); err != nil {
		t.Fatalf("disabled untyped rule changed the original gate: %v\n%s", err, output.String())
	}
	if err := run([]string{"-baseline-write", "-root", root}, &output, &output, loader); err != nil {
		t.Fatal(err)
	}
	head, err := readLists(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	if head.rules["untyped"] {
		t.Fatal("baseline-write initialized untyped")
	}
	for _, lines := range head.files {
		for key := range lines {
			if key.Rule == "untyped" {
				t.Fatalf("baseline-write added untyped before initialization: %+v", key)
			}
		}
	}
}

func TestInventoryModulePartitionsEqualWholeScope(t *testing.T) {
	root, _ := setupFixtureRepo(t)
	loader := fixtureLoader(testExports(t, token.NewFileSet()))
	whole, err := loader(root)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	var sites int
	for _, module := range []string{"alpha", "api"} {
		part, err := load(root, whole.Set, token.NewFileSet(), nil, module)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, part.Files...)
		sites += len(part.Inventory)
		for _, site := range part.Inventory {
			if site.Module != module {
				t.Fatalf("module %s includes %+v", module, site)
			}
		}
	}
	slices.Sort(files)
	slices.Sort(whole.Files)
	if !slices.Equal(files, whole.Files) || sites != len(whole.Inventory) {
		t.Fatalf("partition files=%v sites=%d; whole files=%v sites=%d", files, sites, whole.Files, len(whole.Inventory))
	}
}

type inventoryFixtureImporter struct {
	types.Importer
	packages map[string]*types.Package
}

func (i inventoryFixtureImporter) Import(name string) (*types.Package, error) {
	if pkg := i.packages[name]; pkg != nil {
		return pkg, nil
	}
	return i.Importer.Import(name)
}

func TestInventoryTracksCrossPackageConstructionUses(t *testing.T) {
	root, _ := setupFixtureRepo(t)
	const helperPath = "github.com/sjawhar/envoy/internal/dispatch/alphastore"
	const helper = `package alphastore
import "context"
import "regexp"
import "github.com/jackc/pgx/v5"
func Fragment() string { return "(select "+"a.id)" }
func Mixed(ctx context.Context,tx pgx.Tx) string {
 tx.QueryRow(ctx,"select max(id) from entries")
 return "(select "+"a.id + 1)"
}
func Whole() string { return "select "+"count(*) from entries" }
func Figure(ctx context.Context,tx pgx.Tx,query string) string {
 var result string
 tx.QueryRow(ctx,query).Scan(&result)
 return result
}
func Extend(query string) string { return "with listed as (select 1) "+query }
var slot=regexp.MustCompile("[$]1")
func Bind(source string,values ...string) string {
 return slot.ReplaceAllStringFunc(source,func(string) string { return values[0] })
}
`
	writeFile(t, root, "packages/envoy/internal/dispatch/alphastore/store.go", helper)
	writeFile(t, root, "packages/envoy/internal/dispatch/api/handler.go", `package api
import "context"
import "github.com/jackc/pgx/v5"
import "github.com/sjawhar/envoy/internal/dispatch/alphastore"
func Embed(ctx context.Context,tx pgx.Tx) string {
 return "select "+alphastore.Fragment()+", "+alphastore.Mixed(ctx,tx)+", ("+alphastore.Whole()+") from entries a"
}
func Direct(ctx context.Context,tx pgx.Tx) {
 tx.QueryRow(ctx,alphastore.Whole())
 _=alphastore.Figure(ctx,tx,"select sum(id) from entries")
 _=alphastore.Extend("select * from listed")
 replacement:="(select id from replacement_rows)"
 _=alphastore.Bind("select $1",replacement)
}
`)
	fset := token.NewFileSet()
	imports := testExports(t, fset)
	file, err := parser.ParseFile(fset, filepath.Join(root, "packages/envoy/internal/dispatch/alphastore/store.go"), helper, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	config := types.Config{Importer: imports}
	pkg, err := config.Check(helperPath, fset, []*ast.File{file}, nil)
	if err != nil {
		t.Fatal(err)
	}
	loader := fixtureLoader(inventoryFixtureImporter{Importer: imports, packages: map[string]*types.Package{helperPath: pkg}})
	census, err := loader(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		holder, status, sql string
	}{
		{"Fragment", "unsupported", "(select a.id)"},
		{"Mixed", "unsupported", "(select a.id + 1)"},
		{"Mixed", "static", "select max(id) from entries"},
		{"Whole", "static", "select count(*) from entries"},
		{"Direct", "static", "select sum(id) from entries"},
		{"Direct", "unsupported", "select * from listed"},
		{"Direct", "unsupported", "(select id from replacement_rows)"},
	} {
		if !slices.ContainsFunc(census.Inventory, func(site sqlsites.StatementSite) bool {
			return site.Holder.Name == test.holder && site.Status == test.status && site.SQL == test.sql
		}) {
			t.Errorf("missing %+v in inventory %+v", test, census.Inventory)
		}
	}
}
