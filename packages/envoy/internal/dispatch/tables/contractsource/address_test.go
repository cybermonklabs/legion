package contractsource

import (
	"context"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"testing"

	"golang.org/x/tools/go/ssa"
)

func TestInventoryPreservesCallableAddressMappings(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod": "module example.com/callableaddress\n\ngo 1.27\n",
		"address.go": `package callableaddress

type holder struct { Run func() }

func local(f func()) *func() { return &f }
func field(h *holder) *func() { return &(h.Run) }
`,
	})
	inputs, err := ComputeInputs(root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	program, err := Load(context.Background(), root, inputs, "./...")
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := BuildInventory(program)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range program.SourcePackages[0].Syntax {
		ast.Inspect(file, func(node ast.Node) bool {
			address, ok := node.(*ast.UnaryExpr)
			if !ok || address.Op != token.AND {
				return true
			}
			expr := ast.Unparen(address.X)
			start := program.SSA.Fset.File(expr.Pos()).Offset(expr.Pos())
			index := slices.IndexFunc(inventory.Entries, func(entry InventoryEntry) bool {
				return entry.Key.Source == "root/address.go" && entry.Key.Start == start
			})
			if index < 0 {
				t.Errorf("callable address disappeared at byte %d", start)
				return true
			}
			entry := inventory.Entries[index]
			if entry.Key.Kind != InventoryKind("function_address") || entry.Unmapped || len(entry.Instructions) == 0 {
				t.Errorf("callable address has no distinct mapped obligation: %+v", entry)
				return true
			}
			for _, instruction := range entry.Instructions {
				debug, ok := instruction.(*ssa.DebugRef)
				if !ok || !debug.IsAddr {
					t.Errorf("callable address was mapped as a value read: %T", instruction)
					continue
				}
				pointer, ok := debug.X.Type().Underlying().(*types.Pointer)
				if !ok || !types.Identical(pointer.Elem(), program.SourcePackages[0].TypesInfo.TypeOf(expr)) {
					t.Errorf("callable address points to another compiler type: %s", debug.X.Type())
				}
			}
			for _, missingWitness := range []bool{false, true} {
				bad := inventory
				bad.Entries = slices.Clone(inventory.Entries)
				if missingWitness {
					bad.Entries[index].Instructions = nil
				} else {
					bad.Entries = slices.Delete(bad.Entries, index, index+1)
				}
				if err := VerifyInventory(program, bad); err == nil {
					t.Errorf("callable-address omission was accepted: missingWitness=%t", missingWitness)
				}
			}
			return true
		})
	}
	manifest, err := Analyze(program)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"local", "field"} {
		if !slices.ContainsFunc(manifest.Sites, func(site Site) bool {
			return site.Location.Function == "example.com/callableaddress."+name && len(site.Unknown) != 0
		}) {
			t.Errorf("mapped callable address lost its unresolved alias/escape obligation: %s", name)
		}
	}
}
