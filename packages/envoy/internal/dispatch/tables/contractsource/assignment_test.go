package contractsource

import (
	"context"
	"go/ast"
	"testing"
)

func TestInventoryDistinguishesCallableStoresFromReads(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod": "module example.com/callablestores\n\ngo 1.27\n",
		"read.go": `package callablestores

type holder struct { Run func() }

func assign(h *holder, queue []func(), index func() int, makeHolder func() *holder) func() {
	var release func()
	release = nil
	(release) = h.Run
	release, h.Run = h.Run, release
	_ = release
	h.Run = nil
	queue[index()] = nil
	makeHolder().Run = nil
	return h.Run
}
func reassign(release func(error) error, acquire func() (func(error) error, error)) func(error) error {
	release, err := acquire()
	_ = err
	return release
}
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
			var expressions []ast.Expr
			var kind InventoryKind
			switch node := node.(type) {
			case *ast.AssignStmt:
				for _, lhs := range node.Lhs {
					start := program.SSA.Fset.File(lhs.Pos()).Offset(lhs.Pos())
					for _, entry := range inventory.Entries {
						if entry.Key.Source == "root/read.go" && entry.Key.Start == start && entry.Key.Kind == InventoryFunctionValue {
							t.Errorf("callable store was classified as a read: %+v", entry)
						}
					}
				}
			case *ast.CallExpr:
				expressions, kind = []ast.Expr{node}, InventoryCall
			case *ast.ReturnStmt:
				expressions, kind = node.Results, InventoryFunctionValue
			}
			for _, expression := range expressions {
				start := program.SSA.Fset.File(expression.Pos()).Offset(expression.Pos())
				found := false
				for _, entry := range inventory.Entries {
					if entry.Key.Source == "root/read.go" && entry.Key.Start == start && entry.Key.Kind == kind && !entry.Unmapped && len(entry.Instructions) != 0 {
						found = true
					}
				}
				if !found {
					t.Errorf("callable read or assignment-target evaluation lost its compiler mapping: kind=%s span=%d", kind, start)
				}
			}
			return true
		})
	}
}
