package decisionsdoc

import (
	"go/ast"
	"go/token"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name: "decisionsdoc",
	Doc:  "reports a function or method named issueDecisionsDocument that internal/dispatch/api declares outside its tests, and an api package whose non-test files declare no keepDecision",
	Run:  run,
}

const (
	apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"
	reader     = "issueDecisionsDocument"
	keep       = "keepDecision"
)

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != apiPackage {
		return nil, nil
	}
	kept := false
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok {
				continue
			}
			switch function.Name.Name {
			case reader:
				report.Reportf(pass, function.Name.Pos(), "api declares %s, the reader of an issue's decisions document, which is retired: an issue's decisions are decision nodes of its spec, which the Decisions read answers; delete it",
					reader)
			case keep:
				kept = true
			}
		}
	}
	if !kept {
		report.Absence(pass, token.NoPos, "api declares no %s, the Keep a person gives a decision node: TestNoReadReachesTheDecisionsDocument (cmd/dispatch/document_gone_test.go) drives it across a release", keep)
	}
	return nil, nil
}
