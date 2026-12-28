package changekinds

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/astread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name: "changekinds",
	Doc:  "reports, in internal/dispatch/delivery, a constant of a non-test file whose name starts ChangeKind that changeKinds (change_outbox_test.go) does not name or that is declared with no string literal of its own, and an entry of changeKinds that is no identifier of such a constant",
	Run:  run,
}

const (
	deliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"
	census          = "changeKinds"
	kindPrefix      = "ChangeKind"
)

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != deliveryPackage {
		return nil, nil
	}
	var source []*ast.File
	tests := false
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			tests = true
			continue
		}
		source = append(source, file)
	}
	if !tests {
		return nil, nil
	}
	value := astread.Value(pass.Files, census)
	if value == nil {
		report.Absence(pass, token.NoPos, "no test file of package delivery declares %s with a value, so nothing holds the kinds the change log's check constraint must admit to the package's %s constants", census, kindPrefix)
		return nil, nil
	}
	literal, isLiteral := astread.Composite(pass, value, census, "the kinds it names")
	if !isLiteral {
		return nil, nil
	}

	kinds := declaredKinds(pass, source)
	named := map[*types.Const]bool{}
	for _, element := range literal.Elts {
		kind := kindNamed(pass, element, kinds)
		if kind == nil {
			report.Reportf(pass, element.Pos(), "an entry of %s that is no identifier of a %s constant of the package's non-test files: name each kind of change by its constant", census, kindPrefix)
			continue
		}
		named[kind] = true
	}
	for _, kind := range kinds {
		if !named[kind.object] {
			report.Reportf(pass, kind.name.Pos(), "%s is a kind of change that %s does not name, so the test of the change log's check constraint never holds the constraint to it: add it to the census",
				kind.name.Name, census)
		}
	}
	return nil, nil
}

type kind struct {
	name   *ast.Ident
	object *types.Const
}

func declaredKinds(pass *analysis.Pass, source []*ast.File) []kind {
	var kinds []kind
	for _, file := range source {
		for _, declaration := range file.Decls {
			general, isGeneral := declaration.(*ast.GenDecl)
			if !isGeneral || general.Tok != token.CONST {
				continue
			}
			for _, spec := range general.Specs {
				value := spec.(*ast.ValueSpec)
				for index, name := range value.Names {
					if !strings.HasPrefix(name.Name, kindPrefix) {
						continue
					}
					if object, isConst := pass.TypesInfo.Defs[name].(*types.Const); isConst {
						kinds = append(kinds, kind{name: name, object: object})
					}
					if index >= len(value.Values) {
						report.Reportf(pass, name.Pos(), "%s declares no value of its own: declare it with the string literal of the kind it is", name.Name)
						continue
					}
					if literal, isLiteral := value.Values[index].(*ast.BasicLit); !isLiteral || literal.Kind != token.STRING {
						report.Reportf(pass, name.Pos(), "%s is declared with %s, which is no string literal: declare it with the string literal of the kind it is",
							name.Name, types.ExprString(value.Values[index]))
					}
				}
			}
		}
	}
	return kinds
}

func kindNamed(pass *analysis.Pass, element ast.Expr, kinds []kind) *types.Const {
	identifier, isIdentifier := element.(*ast.Ident)
	if !isIdentifier {
		return nil
	}
	object, _ := pass.TypesInfo.Uses[identifier].(*types.Const)
	if object == nil || !slices.ContainsFunc(kinds, func(k kind) bool { return k.object == object }) {
		return nil
	}
	return object
}
