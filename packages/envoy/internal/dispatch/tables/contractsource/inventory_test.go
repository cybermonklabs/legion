package contractsource

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
)

const inventoryDependency = "example.com/contractsource/inventory/dependency"

var inventoryFixture = sync.OnceValues(func() (*Program, error) {
	root, err := filepath.Abs("testdata/inventory")
	if err != nil {
		return nil, err
	}
	inputs, err := ComputeInputs(root, sampleRevision, BuildSelection{
		GOOS: "linux", GOARCH: "amd64", Patterns: []string{"./entry"},
	})
	if err != nil {
		return nil, err
	}
	return Load(context.Background(), root, inputs, "./entry")
})

func inventoryProgram(t *testing.T) *Program {
	t.Helper()
	program, err := inventoryFixture()
	if err != nil {
		t.Fatal(err)
	}
	return program
}

func TestInventoryAnalyzeIncludesImportedUnvisitedPrivateMethod(t *testing.T) {
	manifest, err := Analyze(inventoryProgram(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, site := range manifest.Sites {
		if !strings.HasSuffix(site.Location.Function, ".unvisited") ||
			!strings.Contains(site.Location.Function, "/dependency.private)") {
			continue
		}
		for _, dependency := range site.Dependencies {
			if dependency.Table == "entries" &&
				(dependency.AllColumns || slices.Contains(dependency.Columns, "label")) {
				return
			}
		}
		t.Fatalf("imported private method has no entries.label dependency: %+v", site)
	}
	t.Fatalf("imported unvisited private method was omitted: sites=%+v unknown=%v", manifest.Sites, manifest.Unknown)
}

func TestInventoryIncludesImportedBodiesInitializersAndClosures(t *testing.T) {
	program := inventoryProgram(t)
	inventory, err := BuildInventory(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyInventory(program, inventory); err != nil {
		t.Fatal(err)
	}
	var private, initialized, registered, nested, native, generic, yield bool
	for _, entry := range inventory.Entries {
		if strings.HasSuffix(entry.Key.Source, "_test.go") || entry.Key.Declaration.Name == "testOnly" {
			t.Fatalf("test-only source entered selected inventory: %+v", entry)
		}
		if entry.Function == nil || entry.Key.Source == "" || entry.Key.Start < 0 || entry.Key.End <= entry.Key.Start || entry.Key.Lexical == "" {
			t.Fatalf("entry has no canonical source/body identity: %+v", entry)
		}
		if entry.Key.Package != inventoryDependency {
			continue
		}
		switch entry.Key.Declaration.Name {
		case "unvisited":
			if entry.Key.Kind == InventoryBody {
				private = entry.Key.Declaration.Receiver == inventoryDependency+".private" && slices.Contains(inventory.Functions, entry.Function)
			}
		case "Initialized":
			initialized = initialized || entry.Key.Kind == InventoryInitializer
		case "Registered":
			registered = registered || entry.Key.Kind == InventoryBody && strings.Count(entry.Key.Lexical, "closure@") == 2
		case "initializerClosures":
			nested = nested || entry.Key.Kind == InventoryBody && strings.Contains(entry.Key.Lexical, "/closure@")
		case "native":
			native = entry.Key.Kind == InventoryDeclaration && entry.Bodyless && entry.Function.Blocks == nil
		case "generic":
			generic = generic || entry.Key.Kind == InventoryBody && entry.Function.TypeParams().Len() == 1
		case "rangeBody":
			yield = yield || entry.Key.Kind == InventoryBody && entry.Function.Synthetic == "range-over-func yield"
		}
	}
	if !private || !initialized || !registered || !nested || !native || !generic || !yield {
		t.Fatalf("inventory omissions: private=%t initializer=%t initializer nested closure=%t nested closure=%t bodyless=%t generic=%t yield=%t", private, initialized, registered, nested, native, generic, yield)
	}
	for _, path := range []string{inventoryDependency, "github.com/jackc/pgx/v5", "github.com/jackc/pgx/v5/pgconn", "github.com/jackc/pgx/v5/pgproto3"} {
		if !slices.ContainsFunc(inventory.Entries, func(entry InventoryEntry) bool { return entry.Key.Package == path && entry.Key.Kind == InventoryBody }) {
			t.Errorf("imported source package %s has no inventoried body", path)
		}
	}
}

func TestInventoryRetainsCallsValuesAndExecutionObligations(t *testing.T) {
	inventory, err := BuildInventory(inventoryProgram(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		owner, target string
		kind          InventoryKind
		index         int
		argument      sqlsites.ArgumentKind
		dynamic       bool
	}{
		{"direct", "Exec", InventoryCall, 1, sqlsites.StatementArgument, true},
		{"expression", "Exec", InventoryCall, 2, sqlsites.StatementArgument, true},
		{"methodValue", "Exec", InventoryFunctionValue, 1, sqlsites.StatementArgument, true},
		{"batch", "Queue", InventoryCall, 0, sqlsites.StatementArgument, false},
		{"batch", "ExecBatch", InventoryCall, 1, sqlsites.BatchArgument, false},
		{"prepared", "ExecPrepared", InventoryCall, 1, sqlsites.PreparedNameArgument, false},
		{"batch", "ExecPrepared", InventoryCall, 0, sqlsites.PreparedNameArgument, false},
	} {
		t.Run(test.owner+"/"+test.target, func(t *testing.T) {
			entry := inventoryFind(t, inventory, test.owner, test.kind, test.target)
			want := &sqlsites.ExecutionArgument{Kind: test.argument, Index: test.index}
			if !reflect.DeepEqual(entry.Execution, want) || entry.Dynamic != test.dynamic || entry.Unmapped || len(entry.Instructions) == 0 {
				t.Fatalf("typed callable obligation = %+v, want argument=%+v dynamic=%t with SSA witness", entry, want, test.dynamic)
			}
		})
	}
	for _, test := range []struct{ owner, target string }{
		{"raw", "Frontend"}, {"raw", "Send"}, {"raw", "Flush"}, {"batch", "Exec"},
	} {
		entry := inventoryFind(t, inventory, test.owner, InventoryCall, test.target)
		if entry.Execution != nil || entry.Key.Target.Package == "" || entry.Unmapped {
			t.Errorf("ordinary prepared/raw/callback obligation was dropped or mislabeled: %+v", entry)
		}
	}
	ordinary := inventoryFind(t, inventory, "ordinaryValues", InventoryFunctionValue, "ordinary")
	if ordinary.Dynamic || ordinary.Unmapped {
		t.Fatalf("ordinary function value has no exact witness: %+v", ordinary)
	}
	for _, owner := range []string{"callbacks", "methodValue", "dispatch"} {
		if !slices.ContainsFunc(inventory.Entries, func(entry InventoryEntry) bool {
			return entry.Key.Package == inventoryDependency && entry.Key.Declaration.Name == owner && entry.Key.Kind == InventoryCall && entry.Dynamic && entry.Key.Target.Name == "" && !entry.Unmapped
		}) {
			t.Errorf("%s lost its unresolved callable target", owner)
		}
	}
	if !slices.ContainsFunc(inventory.Entries, func(entry InventoryEntry) bool {
		return entry.Key.Package == inventoryDependency && entry.Key.Declaration.Name == "callbacks" && entry.Key.Kind == InventoryFunctionValue && entry.Dynamic && entry.Key.Target.Name == "" && !entry.Unmapped
	}) {
		t.Error("function-typed field value was omitted")
	}
}

func TestInventoryDistinguishesSameLineCallsAndUnloweredSource(t *testing.T) {
	program := inventoryProgram(t)
	inventory, err := BuildInventory(program)
	if err != nil {
		t.Fatal(err)
	}
	var calls []InventoryEntry
	for _, entry := range inventory.Entries {
		if entry.Key.Package == inventoryDependency && entry.Key.Declaration.Name == "sameLine" && entry.Key.Kind == InventoryCall {
			calls = append(calls, entry)
		}
	}
	if len(calls) != 2 || calls[0].Key == calls[1].Key || calls[0].Key.End > calls[1].Key.Start {
		t.Fatalf("same-line execution identities = %+v; want two distinct byte spans", calls)
	}
	positions := make([]token.Position, 0, 2)
	for _, call := range calls {
		if len(call.Instructions) != 1 {
			t.Fatalf("same-line call has no single exact SSA witness: %+v", call)
		}
		positions = append(positions, program.SSA.Fset.PositionFor(call.Instructions[0].(ssa.CallInstruction).Common().Pos(), false))
	}
	if positions[0].Line != positions[1].Line || positions[0].Column == positions[1].Column {
		t.Fatalf("fixture calls are not distinct same-line compiler locations: %+v", positions)
	}
	dead := inventoryFind(t, inventory, "dead", InventoryCall, "ordinary")
	if !dead.Unmapped || len(dead.Instructions) != 0 || dead.Function == nil {
		t.Fatalf("compiler-eliminated source call was hidden instead of retained: %+v", dead)
	}
}

func TestInventoryCoverageRejectsMissingDuplicateExtraAndChangedMappings(t *testing.T) {
	program := inventoryProgram(t)
	inventory, err := BuildInventory(program)
	if err != nil {
		t.Fatal(err)
	}
	ordinary := inventoryFind(t, inventory, "ordinaryValues", InventoryFunctionValue, "ordinary")
	index := slices.IndexFunc(inventory.Entries, func(entry InventoryEntry) bool { return entry.Key == ordinary.Key })
	for _, test := range []struct {
		name   string
		mutate func(*ExecutionInventory)
	}{
		{"missing execution with no SQL dependencies", func(i *ExecutionInventory) { i.Entries = slices.Delete(i.Entries, index, index+1) }},
		{"duplicate", func(i *ExecutionInventory) { i.Entries = append(i.Entries, ordinary) }},
		{"extra", func(i *ExecutionInventory) {
			extra := ordinary
			extra.Key.Start++
			i.Entries = append(i.Entries, extra)
		}},
		{"missing source body", func(i *ExecutionInventory) { i.Entries[index].Function = nil }},
		{"replaced source body", func(i *ExecutionInventory) { i.Entries[index].Function = program.Packages[0].Func("Entry") }},
		{"missing instruction", func(i *ExecutionInventory) { i.Entries[index].Instructions = nil }},
		{"replaced instruction", func(i *ExecutionInventory) {
			other := inventoryFind(t, inventory, "direct", InventoryCall, "Exec")
			i.Entries[index].Instructions = other.Instructions
		}},
		{"changed dynamic capability", func(i *ExecutionInventory) { i.Entries[index].Dynamic = !i.Entries[index].Dynamic }},
		{"changed unmapped state", func(i *ExecutionInventory) { i.Entries[index].Unmapped = !i.Entries[index].Unmapped }},
		{"missing root", func(i *ExecutionInventory) { i.Functions = i.Functions[1:] }},
		{"duplicate root", func(i *ExecutionInventory) { i.Functions = append(i.Functions, i.Functions[0]) }},
		{"changed inputs", func(i *ExecutionInventory) { i.Inputs.Revision = strings.Repeat("f", 40) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			bad := inventory
			bad.Entries = slices.Clone(inventory.Entries)
			bad.Functions = slices.Clone(inventory.Functions)
			test.mutate(&bad)
			if err := VerifyInventory(program, bad); err == nil {
				t.Fatal("incomplete or changed analyzed inventory was accepted")
			}
		})
	}
}

func TestInventoryExpectedCoverageIsIndependentOfSSAAndManifest(t *testing.T) {
	program := inventoryProgram(t)
	copy := *program
	copy.SSA, copy.Packages = nil, nil
	expected, err := ExpectedCoverage(&copy)
	if err != nil {
		t.Fatal(err)
	}
	if len(expected.Entries) == 0 || !slices.ContainsFunc(expected.Entries, func(entry InventoryEntry) bool {
		return entry.Key.Package == inventoryDependency && entry.Key.Declaration.Name == "unvisited" && entry.Key.Kind == InventoryCall
	}) {
		t.Fatal("typed-AST account depends on SSA or omitted the imported private method")
	}
	for _, entry := range expected.Entries {
		if entry.Function != nil || len(entry.Instructions) != 0 {
			t.Fatalf("independent account contains an SSA witness: %+v", entry)
		}
	}
}

func TestInventoryRejectsMissingSourceTypeAndBodyMappings(t *testing.T) {
	program := inventoryProgram(t)
	if _, err := BuildInventory(program); err != nil {
		t.Fatalf("valid compiler fixture before mapping mutations: %v", err)
	}
	for _, test := range []struct {
		name   string
		mutate func(*Program)
	}{
		{"source identity", func(p *Program) {
			p.SourceFiles = maps.Clone(p.SourceFiles)
			delete(p.SourceFiles, "root/dependency/dependency.go")
		}},
		{"syntax", func(p *Program) { inventoryDependencyCopy(p).Syntax = nil }},
		{"type info", func(p *Program) { inventoryDependencyCopy(p).TypesInfo = nil }},
		{"declaration type", func(p *Program) {
			pkg := inventoryDependencyCopy(p)
			info := *pkg.TypesInfo
			info.Defs = maps.Clone(info.Defs)
			for id, object := range info.Defs {
				if object, ok := object.(*types.Func); ok && object.Name() == "unvisited" {
					delete(info.Defs, id)
				}
			}
			pkg.TypesInfo = &info
		}},
		{"call type", func(p *Program) {
			pkg := inventoryDependencyCopy(p)
			info := *pkg.TypesInfo
			info.Types = maps.Clone(info.Types)
			for _, file := range pkg.Syntax {
				ast.Inspect(file, func(node ast.Node) bool {
					if call, ok := node.(*ast.CallExpr); ok {
						delete(info.Types, call.Fun)
					}
					return true
				})
			}
			pkg.TypesInfo = &info
		}},
		{"call receiver selection", func(p *Program) {
			pkg := inventoryDependencyCopy(p)
			info := *pkg.TypesInfo
			info.Selections = maps.Clone(info.Selections)
			for selector := range info.Selections {
				delete(info.Selections, selector)
			}
			pkg.TypesInfo = &info
		}},
		{"call object", func(p *Program) {
			pkg := inventoryDependencyCopy(p)
			info := *pkg.TypesInfo
			info.Uses = maps.Clone(info.Uses)
			for ident, object := range info.Uses {
				if fn, ok := object.(*types.Func); ok && fn.Name() == "Exec" {
					delete(info.Uses, ident)
				}
			}
			pkg.TypesInfo = &info
		}},
		{"imported package", func(p *Program) {
			entry := *p.SourcePackages[0]
			entry.Imports = maps.Clone(entry.Imports)
			delete(entry.Imports, inventoryDependency)
			p.SourcePackages = []*packages.Package{&entry}
		}},
		{"SSA body", func(p *Program) { p.SSA = ssa.NewProgram(p.SSA.Fset, ssa.GlobalDebug) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			bad := *program
			test.mutate(&bad)
			if _, err := BuildInventory(&bad); err == nil {
				t.Fatal("missing source/type/compiler mapping was accepted")
			}
		})
	}
}

func TestInventoryJSONExcludesCompilerPointers(t *testing.T) {
	inventory, err := BuildInventory(inventoryProgram(t))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(inventory)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Inputs  Inputs                       `json:"inputs"`
		Entries []map[string]json.RawMessage `json:"entries"`
	}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded.Inputs, inventory.Inputs) || len(decoded.Entries) != len(inventory.Entries) {
		t.Fatal("serialized inventory lost its input binding or entries")
	}
	for _, entry := range decoded.Entries {
		for key := range entry {
			if !slices.Contains([]string{"key", "execution", "dynamic", "bodyless", "unmapped"}, key) {
				t.Errorf("unexpected serialized compiler state %q", key)
			}
		}
	}
}

func inventoryFind(t *testing.T, inventory ExecutionInventory, owner string, kind InventoryKind, target string) InventoryEntry {
	t.Helper()
	var matches []InventoryEntry
	for _, entry := range inventory.Entries {
		if entry.Key.Package == inventoryDependency && entry.Key.Declaration.Name == owner && entry.Key.Kind == kind && entry.Key.Target.Name == target {
			matches = append(matches, entry)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("inventory %s %s target %s has %d entries: %+v", owner, kind, target, len(matches), matches)
	}
	return matches[0]
}

func inventoryDependencyCopy(program *Program) *packages.Package {
	entry := *program.SourcePackages[0]
	entry.Imports = maps.Clone(entry.Imports)
	dependency := *entry.Imports[inventoryDependency]
	entry.Imports[inventoryDependency] = &dependency
	program.SourcePackages = []*packages.Package{&entry}
	return &dependency
}

func TestInventoryResolvesVendoredImports(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod":  "module example.com/vendoredimports\n\ngo 1.27\n",
		"read.go": "package vendoredimports\n\nimport \"net\"\n\nvar Dial = net.Dial\n",
	})
	inputs, err := ComputeInputs(root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	program, err := Load(context.Background(), root, inputs, "./...")
	if err != nil {
		t.Fatal(err)
	}
	pkgs, err := inventoryPackages(program)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, pkg := range pkgs {
		found = found || pkg.PkgPath == "vendor/golang.org/x/net/dns/dnsmessage"
	}
	if !found {
		t.Fatal("vendored resolver source was omitted")
	}
	for _, wrongTypes := range []bool{false, true} {
		bad := *program
		entry := *program.SourcePackages[0]
		entry.Imports = maps.Clone(entry.Imports)
		network := *entry.Imports["net"]
		network.Imports = maps.Clone(network.Imports)
		const sourceImport = "golang.org/x/net/dns/dnsmessage"
		if wrongTypes {
			dependency := *network.Imports[sourceImport]
			dependency.Types = types.NewPackage(dependency.PkgPath, dependency.Name)
			network.Imports[sourceImport] = &dependency
		} else {
			delete(network.Imports, sourceImport)
		}
		entry.Imports["net"] = &network
		bad.SourcePackages = []*packages.Package{&entry}
		if _, err := inventoryPackages(&bad); err == nil {
			t.Fatalf("missing vendored compiler identity was accepted: wrongTypes=%t", wrongTypes)
		}
	}
}
