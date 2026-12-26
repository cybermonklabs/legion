package program_test

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestInitializationRecordsKeepZeroBranchesAndDistinctStores(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/initrecords"
	pkg := initializationSummary(t, path, map[string]string{
		"first.go": `package initrecords
var values []string
var early = values
var choose bool
func init() { if choose { values = []string{"one"} } else { values = []string{"two"} } }
`,
		"second.go": `package initrecords
func init() { values = []string{"three"} }
`,
	})
	index := slices.IndexFunc(pkg.TextInitializations, func(each program.TextInitialization) bool { return each.Name == path+".values" })
	if index < 0 {
		t.Fatal("the initialized collection has no initialization record")
	}
	held := pkg.TextInitializations[index]
	if held.Zero.Kind != program.TextDeps || held.Zero.Name != "nil collection" || len(held.Stores) != 3 || len(held.Failures) != 0 {
		t.Fatalf("initialization loses nil, a branch, or a store: %#v", held)
	}
	identities := map[string]bool{}
	for _, store := range held.Stores {
		if store.ID.File == "" || store.ID.Init != 1 || store.ID.Statement == "" || store.Body == "" || store.Code == "" {
			t.Errorf("store loses its stable source identity: %#v", store)
		}
		identity := store.ID.File + ":" + store.ID.Statement
		if identities[identity] {
			t.Errorf("two stores share identity %s", identity)
		}
		identities[identity] = true
	}
	if !slices.Contains(pkg.AssignedVars, path+".values") {
		t.Error("initialization removed the variable from the complete write inventory")
	}
}

func TestInitializationRegistryKeysDoNotExecuteFunctionValues(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/initregistry"
	pkg := collectionSummary(t, path, `package initregistry
import ("maps"; "slices"; "strings")
const first = "one"
var values []string
var registry = map[string]func() string{first: func() string { return strings.Join(values, ",") }, "two": func() string { return "two" }}
func init() { values = slices.Sorted(maps.Keys(registry)) }
`)
	index := slices.IndexFunc(pkg.TextInitializations, func(each program.TextInitialization) bool { return each.Name == path+".values" })
	if index < 0 || len(pkg.TextInitializations[index].Failures) != 0 || len(pkg.TextInitializations[index].Stores) != 1 {
		t.Fatalf("a key-only read executes registry elements or loses its store: %#v", pkg.TextInitializations)
	}
	held := pkg.TextInitializations[index]
	if len(held.Proof) == 0 || !slices.ContainsFunc(held.Proof, func(line string) bool { return strings.Contains(line, "toolchain ") }) {
		t.Fatalf("key enumeration has no checked source/toolchain identity: %#v", held)
	}
}

func TestInitializationRegistryConstructorsAndFilteredKeys(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/initfiltered"
	pkg := collectionSummary(t, path, `package initfiltered
import ("maps"; "slices"; "strings")
type entry struct { load func() string; marked bool }
func loaded(load func() string) entry { return entry{load: load, marked: true} }
func unloaded() entry { return entry{marked: true} }
var declared = make(map[string]entry)
func register(key string, value entry) bool { if _, ok := declared[key]; ok { panic("duplicate") }; declared[key] = value; return true }
var _ = register("one", loaded(func() string { return strings.Join(values, ",") }))
var _ = register("two", unloaded())
var registry map[string]entry
var values []string
func keys() []string { return slices.Sorted(maps.Keys(registry)) }
func filtered(keep func(entry) bool) []string { var result []string; for _, key := range keys() { if keep(registry[key]) { result = append(result, key) } }; return result }
func derive() { values = filtered(func(value entry) bool { return value.load != nil }) }
func init() { registry = declared; derive() }
`)
	index := slices.IndexFunc(pkg.TextInitializations, func(each program.TextInitialization) bool { return each.Name == path+".values" })
	if index < 0 || len(pkg.TextInitializations[index].Failures) != 0 || len(pkg.TextInitializations[index].Stores) != 1 {
		t.Fatalf("finite registered constructor/filter initialization refuses: %#v", pkg.TextInitializations)
	}
}

func initializationSummary(t *testing.T, path string, files map[string]string) *program.Package {
	t.Helper()
	sources := map[string]string{}
	for name, source := range files {
		sources[path+"/"+name] = source
	}
	dir, cleanup, err := analysistest.WriteFiles(sources)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	var pkg *program.Package
	analyzer := &analysis.Analyzer{Name: "initializationrecords", Doc: "reads exact initialization stores", Requires: []*analysis.Analyzer{program.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			for _, each := range pass.ResultOf[program.Analyzer].(*program.Result).Summary.Packages {
				if each.Path == path {
					pkg = each
				}
			}
			return nil, nil
		}}
	analysistest.Run(t, dir, analyzer, path)
	if pkg == nil {
		t.Fatal("the analyzer produced no initialization package summary")
	}
	return pkg
}
