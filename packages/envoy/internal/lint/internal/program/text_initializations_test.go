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

func TestInitializationRecordsPointerReceiverEscapes(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/initreceivers"
	for _, row := range []struct {
		name, receiver, body, use string
		complete                  bool
	}{
		{"implicit address", "*label", `*value = label(next)`, `order.set("later")`, false},
		{"bound method", "*label", `*value = label(next)`, `set := order.set; set("later")`, false},
		{"value receiver", "label", `value = label(next)`, `order.set("later")`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			pkg := initializationSummary(t, path, map[string]string{"initialization.go": `package initreceivers
type label string
var order label = "declared"
func init() { order = "initial" }
func (value ` + row.receiver + `) set(next string) { ` + row.body + ` }
func change() { ` + row.use + ` }
`})
			index := slices.IndexFunc(pkg.TextInitializations, func(each program.TextInitialization) bool { return each.Name == path+".order" })
			if index < 0 {
				t.Fatal("the scalar has no initialization ledger")
			}
			held := pkg.TextInitializations[index]
			if held.Complete != row.complete || (len(held.Failures) == 0) != row.complete {
				t.Errorf("receiver storage escape complete %t, failures %q; want complete %t", held.Complete, held.Failures, row.complete)
			}
			if !row.complete && !slices.ContainsFunc(held.Writes, func(write program.TextInitializationWrite) bool { return !write.Covered }) {
				t.Error("the receiver escape has no uncovered write")
			}
		})
	}
}

func TestInitializationRegistryRefusesUncertifiedStorageUses(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/initregistryuses"
	for _, row := range []struct {
		name, addition, expression string
		valid                      bool
	}{
		{"plain keys", "", "registry", true},
		{"nested map", `var outer = map[string]map[string]int{"outer": {"inner": 1}}`, `outer["outer"]`, false},
		{"method receiver", `func (value entries) add() { value["extra"] = 1 }; func change() { registry.add() }`, "registry", false},
		{"bound method", `func (value entries) add() { value["extra"] = 1 }; var add = registry.add`, "registry", false},
		{"increment", `func change() { registry["extra"]++ }`, "registry", false},
		{"range store", `func change() { for registry["extra"] = range []int{1} {} }`, "registry", false},
		{"field alias", `var holder struct { values entries }; func change() { holder.values = registry; holder.values["extra"] = 1 }`, "registry", false},
		{"element alias", `var holders [1]entries; func change() { holders[0] = registry; holders[0]["extra"] = 1 }`, "registry", false},
		{"interface alias", `var boxed any = registry; func change() { boxed.(entries)["extra"] = 1 }`, "registry", false},
		{"reader", `func count(values entries) int { return len(values) }; var countKeys = count(registry)`, "registry", true},
		{"reader method", `func (value entries) add() { value["extra"] = 1 }; func read(values entries) { values.add() }; func change() { read(registry) }`, "registry", false},
		{"reader increment", `func read(values entries) { values["extra"]++ }; func change() { read(registry) }`, "registry", false},
		{"reader range", `func read(values entries) { for values["extra"] = range []int{1} {} }; func change() { read(registry) }`, "registry", false},
		{"reader method expression", `func (value entries) merge(other entries) { value["extra"] = 1 }; func change() { entries.merge(registry, nil) }`, "registry", false},
		{"variadic reader", `func read(values ...entries) { for _, value := range values { value["extra"] = 1 } }; func change() { read(registry) }`, "registry", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			pkg := initializationSummary(t, path, map[string]string{"initialization.go": `package initregistryuses
import ("maps"; "slices")
type entries map[string]int
var registry = entries{"one": 1}
var values []string
func init() { values = slices.Sorted(maps.Keys(` + row.expression + `)) }
` + row.addition})
			index := slices.IndexFunc(pkg.TextInitializations, func(each program.TextInitialization) bool { return each.Name == path+".values" })
			if index < 0 {
				t.Fatal("the key supplier has no initialization ledger")
			}
			held := pkg.TextInitializations[index]
			if held.Complete != row.valid || (len(held.Failures) == 0) != row.valid {
				t.Errorf("registry storage complete %t, failures %q; want valid %t", held.Complete, held.Failures, row.valid)
			}
		})
	}
}

func TestInitializationRegistryFilterRequiresFreshAccumulator(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/initfilterstorage"
	for _, row := range []struct {
		name, parameters, prefix, arguments string
		valid                               bool
	}{
		{"fresh local", "", "var result []string;", "", true},
		{"seeded parameter", "result []string, ", "", `[]string{"extra"}, `, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			pkg := initializationSummary(t, path, map[string]string{"initialization.go": `package initfilterstorage
import ("maps"; "slices")
var registry = map[string]int{"one": 1}
var values []string
func filtered(` + row.parameters + `keep func(int) bool) []string { ` + row.prefix + `
for _, key := range slices.Sorted(maps.Keys(registry)) { if keep(registry[key]) { result = append(result, key) } }
return result
}
func init() { values = filtered(` + row.arguments + `func(value int) bool { return value > 0 }) }
`})
			index := slices.IndexFunc(pkg.TextInitializations, func(each program.TextInitialization) bool { return each.Name == path+".values" })
			if index < 0 {
				t.Fatal("the filtered supplier has no initialization ledger")
			}
			held := pkg.TextInitializations[index]
			if held.Complete != row.valid || (len(held.Failures) == 0) != row.valid {
				t.Errorf("filter storage complete %t, failures %q; want valid %t", held.Complete, held.Failures, row.valid)
			}
		})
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
