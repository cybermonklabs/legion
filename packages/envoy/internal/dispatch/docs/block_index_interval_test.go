package docs

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"testing"
)

// Every entry point of the block-index reconciliation loop runs it at BlockIndexReconcileInterval:
// the interval is an argument of runBlockIndexReconciliation, which the pace test drives at 20 ms,
// so each caller in block_index.go states the pace production runs at. The two exported ones are
// RunBlockIndexReconciliation and RunBlockIndexReconciliationOnWake, which cmd/dispatch's startup
// starts. Without this test a caller could pass any interval - an hour, a tick - and no test of
// this package would read it.
func TestEveryEntryPointOfTheBlockIndexLoopPassesTheProductionInterval(t *testing.T) {
	t.Parallel()
	const (
		source    = "block_index.go"
		loop      = "runBlockIndexReconciliation"
		parameter = "interval"
		constant  = "BlockIndexReconcileInterval"
	)
	file, err := parser.ParseFile(token.NewFileSet(), source, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", source, err)
	}
	functions := map[string]*ast.FuncDecl{}
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if ok && function.Body != nil {
			functions[function.Name.Name] = function
		}
	}
	at := -1
	if declared, ok := functions[loop]; ok {
		position := 0
		for _, field := range declared.Type.Params.List {
			for _, name := range field.Names {
				if name.Name == parameter {
					at = position
				}
				position++
			}
			if len(field.Names) == 0 {
				position++
			}
		}
	}
	if at < 0 {
		t.Fatalf("%s declares no %s taking an %s, so this test read no caller's interval at all: give the loop back its %s argument, or state the pace another way here",
			source, loop, parameter, parameter)
	}
	type caller struct {
		name     string
		interval string
	}
	var callers []caller
	for name, function := range functions {
		ast.Inspect(function.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if selected, ok := call.Fun.(*ast.SelectorExpr); !ok || selected.Sel.Name != loop {
				return true
			}
			if at >= len(call.Args) {
				t.Errorf("%s calls %s with %d arguments, too few to hold its %s: this test reads argument %d",
					name, loop, len(call.Args), parameter, at)
				return true
			}
			callers = append(callers, caller{name, types.ExprString(call.Args[at])})
			return true
		})
	}
	if len(callers) == 0 {
		t.Fatalf("no function of %s calls %s, so this test read nothing: name the loop's callers here again", source, loop)
	}
	ran := map[string]string{}
	for _, called := range callers {
		if called.interval != constant {
			t.Errorf("%s runs the block index every %s, want %s: production's pace is that constant's, and only it", called.name, called.interval, constant)
		}
		ran[called.name] = called.interval
	}
	for _, entry := range []string{"RunBlockIndexReconciliation", "RunBlockIndexReconciliationOnWake"} {
		if _, ok := ran[entry]; !ok {
			t.Errorf("%s runs no %s, which this test reads the interval of: the exported entry points are what production starts, so read the pace of this one where it now lives", entry, loop)
		}
	}
}
