// Package trackedtx holds the rule that internal/dispatch/store builds a trackedTx only in its one
// constructor, newTrackedTx.
//
// A trackedTx takes, just before its COMMIT, the commit steps its caller's context carries, and the
// store keeps those steps in more than one slot: a request's write checks in one, its key's commit
// mark in another (beforeCommitOf, internal/dispatch/store/pool.go). newTrackedTx reads every slot,
// so each form of transaction the pool opens, a begin, a held begin and each attempt of a held run,
// takes the same steps, and a slot added later reaches every form. A trackedTx built anywhere else
// names its steps itself and can leave a slot out, and a transaction that leaves out a request's
// write check commits the write the check would have refused.
//
// It reads each file of the package internal/dispatch/store, its test files among them, and reports
// each composite literal whose type is the package's trackedTx outside the body of the function
// newTrackedTx.
package trackedtx

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each trackedTx that internal/dispatch/store builds outside newTrackedTx.
var Analyzer = &analysis.Analyzer{
	Name: "trackedtx",
	Doc:  "reports a composite literal of internal/dispatch/store's trackedTx outside newTrackedTx, the one constructor, which reads every commit step slot a transaction must take",
	Run:  run,
}

const (
	storePath   = "github.com/sjawhar/envoy/internal/dispatch/store"
	typeName    = "trackedTx"
	constructor = "newTrackedTx"
)

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != storePath {
		return nil, nil
	}
	for _, file := range pass.Files {
		for _, decl := range file.Decls {
			if function, ok := decl.(*ast.FuncDecl); ok && function.Recv == nil && function.Name.Name == constructor {
				continue
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				literal, ok := node.(*ast.CompositeLit)
				if ok && isTrackedTx(pass.TypesInfo.TypeOf(literal)) {
					report.Reportf(pass, literal.Pos(), "a %s is built by %s alone, which reads every commit step slot its context carries (beforeCommitOf); call it rather than write the literal", typeName, constructor)
				}
				return true
			})
		}
	}
	return nil, nil
}

func isTrackedTx(t types.Type) bool {
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	object := named.Obj()
	return object.Name() == typeName && object.Pkg() != nil && object.Pkg().Path() == storePath
}
