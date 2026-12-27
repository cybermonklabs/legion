package errorbody

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

var Analyzer = &analysis.Analyzer{
	Name: "errorbody",
	Doc:  "reports, in a non-test file of a package that writes refusals (internal/dispatch's api, routes, identity, githubapi and docs) or of apirefusal, an apicode.Code or apicode.Condition literal, and a refusal body literal that holds members (an apirefusal.ErrorBody or a dispatchwire.Problem) outside apirefusal's newBody; and an apirefusal newBody that holds another number of ErrorBody literals than one",
	Run:  run,
}

const (
	refusalPackage = "github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	writer         = "newBody"
)

var writingPackages = []string{
	routes.APIPackage,
	"github.com/sjawhar/envoy/internal/dispatch/routes",
	"github.com/sjawhar/envoy/internal/dispatch/identity",
	"github.com/sjawhar/envoy/internal/dispatch/githubapi",
	"github.com/sjawhar/envoy/internal/dispatch/docs",
	refusalPackage,
}

var bodyTypes = []string{refusalPackage + ".ErrorBody", "github.com/sjawhar/envoy/dispatchwire.Problem"}

func run(pass *analysis.Pass) (any, error) {
	if !slices.Contains(writingPackages, pass.Pkg.Path()) {
		return nil, nil
	}
	written := 0
	var writerDeclaration *ast.FuncDecl
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		for _, declaration := range file.Decls {
			inWriter := false
			if declared, ok := declaration.(*ast.FuncDecl); ok && declared.Name.Name == writer && pass.Pkg.Path() == refusalPackage {
				inWriter, writerDeclaration = true, declared
			}
			ast.Inspect(declaration, func(node ast.Node) bool {
				literal, ok := node.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if kind, ok := literal.Type.(*ast.SelectorExpr); ok {
					if pkg, ok := kind.X.(*ast.Ident); ok && pkg.Name == "apicode" && (kind.Sel.Name == "Code" || kind.Sel.Name == "Condition") {
						report.Reportf(pass, literal.Pos(), "an apicode.%s literal outside package apicode: name a code through its constant, since the writers answer the zero Code 500 INTERNAL", kind.Sel.Name)
					}
				}
				if len(literal.Elts) == 0 || !refusalBody(pass.TypesInfo.TypeOf(literal)) {
					return true
				}
				if inWriter {
					written++
					return true
				}
				report.Reportf(pass, literal.Pos(), "a refusal body built outside apirefusal's %s: write the refusal through apirefusal.Write, WriteAt or WriteBody, which answer the code by the version of the request's route", writer)
				return true
			})
		}
	}
	if pass.Pkg.Path() != refusalPackage || written == 1 {
		return nil, nil
	}
	at := token.NoPos
	if writerDeclaration != nil {
		at = writerDeclaration.Name.Pos()
	}
	report.Absence(pass, at, "%s holds %d ErrorBody literals, want the one it writes: every refusal's body is made there, by the version its route was mounted at", writer, written)
	return nil, nil
}

func refusalBody(typ types.Type) bool {
	named, ok := types.Unalias(typ).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}
	return slices.Contains(bodyTypes, named.Obj().Pkg().Path()+"."+named.Obj().Name())
}
