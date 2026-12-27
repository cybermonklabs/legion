package storesites

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
	"golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/packages"

	register "github.com/sjawhar/envoy/internal/storesites"
)

func TestSemanticIndexKeepsIndependentObjectCalls(t *testing.T) {
	root := "github.com/sjawhar/envoy/cmd/objectrepeated"
	legacy := "(github.com/nats-io/nats.go.ObjectStore).GetBytes"
	modern := "(github.com/nats-io/nats.go/jetstream.ObjectStore).GetBytes"
	list := register.List{Sites: []register.Site{
		site(root, "known", "(github.com/nats-io/nats.go.ObjectStoreManager).ObjectStore", "OBJ_source", 0, register.VerbInfo),
		site(root, "aliases", streamInfo, "S", 0, register.VerbInfo),
	}}
	for _, row := range []struct{ function, call string }{{"legacy", legacy}, {"modern", modern}, {"ambiguous", "(github.com/nats-io/nats.go.ObjectStore).GetFile"}} {
		for _, ordinal := range []int{0, 2} {
			list.Sites = append(list.Sites,
				site(root, row.function, row.call, "OBJ_A", ordinal, register.VerbMsgGet),
				site(root, row.function, row.call, "OBJ_B", ordinal+1, register.VerbInfo, register.VerbMsgGet))
		}
	}
	for _, ordinal := range []int{0, 1} {
		list.Sites = append(list.Sites,
			site(root, "known", legacy, "OBJ_source", ordinal, register.VerbMsgGet),
			site(root, "known", legacy, "OBJ_target", ordinal, register.VerbInfo, register.VerbMsgGet))
	}
	results := analysistest.Run(t, filepath.Join(analysistest.TestData(), "unlisted"), IndexAnalyzer(list, []string{root}), root)
	if len(results) != 1 || results[0].Result == nil {
		t.Fatalf("index analysis results: %v", results)
	}
	index := results[0].Result.(*register.Index)
	matched := map[register.SiteKey]int{}
	for _, indexed := range index.Sites {
		if indexed.Package != root || indexed.Origin.Path != "cmd/objectrepeated/main.go" || indexed.Origin.Line < 1 || indexed.Origin.Column < 1 {
			t.Fatalf("original site source = %+v", indexed)
		}
		for _, key := range indexed.Keys {
			matched[key]++
			listed := slices.IndexFunc(list.Sites, func(entry register.Site) bool { return entry.SiteKey == key })
			if listed < 0 || !slices.Equal(indexed.Verbs, list.Sites[listed].Verbs) {
				t.Errorf("index allocated %s with verbs %v outside its independent register row", key, indexed.Verbs)
			}
		}
	}
	if len(matched) != len(list.Sites) {
		t.Fatalf("index allocated %d keys, want %d independent keys: %v", len(matched), len(list.Sites), matched)
	}
	for _, entry := range list.Sites {
		if matched[entry.SiteKey] != 1 {
			t.Errorf("register key %s has %d owners, want one", entry.SiteKey, matched[entry.SiteKey])
		}
	}
}

type importerOf map[string]*types.Package

func (i importerOf) Import(path string) (*types.Package, error) { return i[path], nil }

// The build's index is hashed into both audited binaries, and go/packages parses a package's files
// concurrently, so token.Pos orders positions in a file and never the files.
func TestTheIndexIsTheSameInEitherFileParseOrder(t *testing.T) {
	t.Parallel()
	const root = "github.com/sjawhar/envoy/cmd/fileorder"
	const nats = "github.com/nats-io/nats.go"
	directory := filepath.Join(t.TempDir(), "src", filepath.FromSlash(root))
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{
		"a.go": `package main
import "github.com/nats-io/nats.go"
var manager nats.JetStreamManager
var aInfo, _ = manager.StreamInfo("S")
func aRead(js nats.JetStreamManager, name string) { js.StreamInfo(name) }
func aListed(name string) {}
func main() {}
`,
		"b.go": `package main
import "github.com/nats-io/nats.go"
var bInfo, _ = manager.StreamInfo("S")
func bRead(js nats.JetStreamManager, name string) { js.StreamInfo(name) }
func bListed(name string) {}
`,
	}
	names := []string{"a.go", "b.go"}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(sources[name]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	list := register.List{
		Sites: []register.Site{
			site(root, packageLevel, streamInfo, "S", 0, register.VerbInfo),
			site(root, packageLevel, streamInfo, "S", 1, register.VerbInfo),
		},
		Helpers: []register.Helper{
			{Call: root + ".aListed", Names: register.FormStream, Verbs: []register.Verb{register.VerbInfo}},
			{Call: root + ".bListed", Names: register.FormStream, Verbs: []register.Verb{register.VerbInfo}},
		},
	}
	indexed := func(parseOrder ...string) *register.Index {
		t.Helper()
		fset := token.NewFileSet()
		check := func(path, name string, files []*ast.File, imports map[string]*packages.Package) *packages.Package {
			importer := importerOf{}
			for imported, pkg := range imports {
				importer[imported] = pkg.Types
			}
			pkg := &packages.Package{ID: path, PkgPath: path, Name: name, Fset: fset, Syntax: files, Imports: imports, TypesSizes: types.SizesFor("gc", runtime.GOARCH),
				TypesInfo: &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
					Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{}, Implicits: map[ast.Node]types.Object{}, Scopes: map[ast.Node]*types.Scope{}}}
			var err error
			if pkg.Types, err = (&types.Config{Importer: importer, Sizes: pkg.TypesSizes}).Check(path, fset, files, pkg.TypesInfo); err != nil {
				t.Fatal(err)
			}
			return pkg
		}
		stub, err := parser.ParseFile(fset, "nats.go", "package nats\ntype JetStreamManager interface { StreamInfo(string) (any, error) }\n", 0)
		if err != nil {
			t.Fatal(err)
		}
		parsed := map[string]*ast.File{}
		for _, name := range parseOrder {
			if parsed[name], err = parser.ParseFile(fset, filepath.Join(directory, name), nil, parser.ParseComments); err != nil {
				t.Fatal(err)
			}
		}
		library := check(nats, "nats", []*ast.File{stub}, nil)
		loaded := check(root, "main", []*ast.File{parsed["a.go"], parsed["b.go"]}, map[string]*packages.Package{nats: library})
		graph, err := checker.Analyze([]*analysis.Analyzer{IndexAnalyzer(list, []string{root})}, []*packages.Package{loaded}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if action := graph.Roots[0]; action.Err != nil || len(action.Diagnostics) != 0 {
			t.Fatalf("the index of files parsed in the order %q: %v, %+v", parseOrder, action.Err, action.Diagnostics)
		}
		return graph.Roots[0].Result.(*register.Index)
	}
	forward, backward := indexed("a.go", "b.go"), indexed("b.go", "a.go")
	if len(forward.Sites) != 2 || len(forward.Entries) != 4 {
		t.Fatalf("the index holds %d sites and %d helper entries, want a site and two entries of each file", len(forward.Sites), len(forward.Entries))
	}
	for i, path := range []string{"cmd/fileorder/a.go", "cmd/fileorder/b.go"} {
		for _, index := range []*register.Index{forward, backward} {
			if at := index.Sites[i]; at.Origin.Path != path || !slices.Equal(at.Keys, []register.SiteKey{list.Sites[i].SiteKey}) {
				t.Errorf("site %d is %v of %s, want ordinal %d of %s", i, at.Keys, at.Origin.Path, i, path)
			}
		}
	}
	first, err := json.Marshal(forward)
	if err != nil {
		t.Fatal(err)
	}
	second, err := json.Marshal(backward)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Errorf("one package gives two indexes:\n%s\n%s", first, second)
	}
}
