// Package flusherror holds the rule that every writer of the Dispatch server that flushes also
// passes a failed flush up: a type declared in a non-test file of a package under
// internal/dispatch that has http.Flusher's method, Flush(), also has FlushError() error.
//
// http.ResponseController.Flush calls a writer's FlushError where it has one and otherwise calls
// its Flush and answers nil. A wrapper with a plain Flush therefore turns a flush the connection
// failed into a success for every handler above it: a streamed answer whose client is gone, or
// whose last flush failed, would be logged as whole and never counted as an early end. Each
// writer's FlushError returns its inner writer's (http.NewResponseController(inner).Flush()), which
// TestEveryFlushingWriterPassesTheFlushErrorUp (internal/dispatch/api/flush_error_test.go) drives
// for each writer of the tree.
//
// It reads the method declarations of each non-test file of the package, by their receiver's base
// type, so a writer whose FlushError is declared in another file of the package passes.
package flusherror

import (
	"go/ast"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each Flush() of a type of a non-test file under internal/dispatch whose type
// declares no FlushError() error.
var Analyzer = &analysis.Analyzer{
	Name: "flusherror",
	Doc:  "reports a type declared in a non-test file of a package under internal/dispatch that has the method Flush() and no method FlushError() error, which http.ResponseController.Flush would call in place of it, so a failed flush would answer nil",
	Run:  run,
}

// server is the import path of the Dispatch server's tree, whose packages the rule reads.
const server = "github.com/sjawhar/envoy/internal/dispatch"

func run(pass *analysis.Pass) (any, error) {
	if path := pass.Pkg.Path(); path != server && !strings.HasPrefix(path, server+"/") {
		return nil, nil
	}
	flushes := map[string]*ast.FuncDecl{}
	passesUp := map[string]bool{}
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok {
				continue
			}
			receiver, _, ok := astread.Receiver(fn)
			if !ok {
				continue
			}
			switch {
			case fn.Name.Name == "Flush" && fn.Type.Params.NumFields() == 0 && fn.Type.Results.NumFields() == 0:
				flushes[receiver] = fn
			case fn.Name.Name == "FlushError" && fn.Type.Params.NumFields() == 0 && answersError(fn.Type.Results):
				passesUp[receiver] = true
			}
		}
	}
	for receiver, fn := range flushes {
		if passesUp[receiver] {
			continue
		}
		report.Reportf(pass, fn.Pos(), "%s.Flush flushes with no FlushError() error beside it, so http.ResponseController.Flush calls Flush and answers nil, and a flush the connection failed reads as a success to every handler above it: "+
			"give %s a FlushError that returns its inner writer's (http.NewResponseController(inner).Flush()), and drive it in TestEveryFlushingWriterPassesTheFlushErrorUp",
			receiver, receiver)
	}
	return nil, nil
}

// answersError is whether results is the one result error.
func answersError(results *ast.FieldList) bool {
	if results.NumFields() != 1 {
		return false
	}
	name, ok := results.List[0].Type.(*ast.Ident)
	return ok && name.Name == "error"
}
