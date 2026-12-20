// Package decisionsdoc holds the rule that package internal/dispatch/api keeps no reader of an
// issue's decisions document, and keeps the Keep a person gives a decision.
//
// An issue's decisions are decision nodes of its spec, and its decisions.md is retired: the
// Decisions read answers the nodes, and no read reaches the document (cmd/dispatch/
// document_gone_test.go, TestNoReadReachesTheDecisionsDocument, holds a whole release of it end to
// end). So no non-test file of api declares a function or method named issueDecisionsDocument, the
// reader of the document, and one declares keepDecision, the Keep, which acts on a decision node.
package decisionsdoc

import (
	"go/ast"
	"go/token"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports a declaration of issueDecisionsDocument in api, and an api that declares no
// keepDecision.
var Analyzer = &analysis.Analyzer{
	Name: "decisionsdoc",
	Doc:  "reports a function or method named issueDecisionsDocument that internal/dispatch/api declares outside its tests, and an api package whose non-test files declare no keepDecision",
	Run:  run,
}

const (
	// apiPackage is the package the rule reads.
	apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"
	// reader is the retired reader of an issue's decisions document, and keep the Keep of a
	// decision.
	reader = "issueDecisionsDocument"
	keep   = "keepDecision"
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
