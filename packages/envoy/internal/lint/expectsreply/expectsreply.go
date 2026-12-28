package expectsreply

import (
	"go/ast"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name: "expectsreply",
	Doc:  "reports a non-test file under internal/dispatch that names contracts.ExpectsReplyNone or listenerwire.ExpectsReplyNone, the expects_reply that marshals to false, which a listener built before #2903 cannot read",
	Run:  run,
}

const (
	server     = "github.com/sjawhar/envoy/internal/dispatch"
	falseReply = "ExpectsReplyNone"
)

var qualifiers = []string{"contracts", "listenerwire"}

func run(pass *analysis.Pass) (any, error) {
	if path := pass.Pkg.Path(); path != server && !strings.HasPrefix(path, server+"/") {
		return nil, nil
	}
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		ast.Inspect(file, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != falseReply {
				return true
			}
			qualifier, ok := selector.X.(*ast.Ident)
			if !ok || !slices.Contains(qualifiers, qualifier.Name) {
				return true
			}
			report.Reportf(pass, selector.Pos(), "%s.%s marshals to the JSON literal false, which no listener built before #2903 can read: leave the field out instead",
				qualifier.Name, falseReply)
			return false
		})
	}
	return nil, nil
}
