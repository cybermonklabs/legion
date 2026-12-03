// Package changekinds holds the Go half of the change log's census of kinds
// (TestEveryChangeKindIsAdmittedByTheChangeLog, internal/dispatch/delivery/change_outbox_test.go):
// changeKinds, the census of that file, names every constant of a non-test file of package
// internal/dispatch/delivery whose name starts ChangeKind (changes.go), each by its identifier,
// and each such constant is declared with a string literal of its own.
//
// Each kind of change is a value a writer logs in delivery_changes, and the table's check
// constraint admits only the kinds it lists. The test reads the constraint from Postgres and
// holds what it admits to the census and the reserved kinds, so a kind the census leaves out is
// one a writer may log and the constraint refuse with no test failing first. A kind declared with
// no value of its own (one that repeats the expression above it) or with an expression the
// reader must work out is a kind whose value the census does not spell where the constant is
// declared. The rule reports:
//
//   - each such constant the census does not name, at its declaration;
//   - each such constant declared with no value of its own or with a value that is no string
//     literal, at its declaration;
//   - each entry of the census that is no identifier of such a constant, at the entry;
//   - a test pass whose files declare no census, and a census that is no composite literal.
//
// The constants are those of the package's top-level const declarations in its non-test files.
// The census is a test file's, so the rule is judged in the pass of package delivery whose files
// hold its test files; the package's plain pass reports nothing. The Postgres half of the test,
// which reads the constraint, stays a test.
package changekinds

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each ChangeKind constant of package delivery that changeKinds does not name or
// that is declared with no string literal of its own, and each entry of changeKinds that is no
// such constant.
var Analyzer = &analysis.Analyzer{
	Name: "changekinds",
	Doc:  "reports, in internal/dispatch/delivery, a constant of a non-test file whose name starts ChangeKind that changeKinds (change_outbox_test.go) does not name or that is declared with no string literal of its own, and an entry of changeKinds that is no identifier of such a constant",
	Run:  run,
}

const (
	// deliveryPackage is the package whose source and test files the rule reads.
	deliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"
	// census is the test file's variable that names the kinds of change.
	census = "changeKinds"
	// kindPrefix starts the name of each kind of change.
	kindPrefix = "ChangeKind"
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
	value := censusValue(pass)
	if value == nil {
		report.Absence(pass, token.NoPos, "no test file of package delivery declares %s with a value, so nothing holds the kinds the change log's check constraint must admit to the package's %s constants", census, kindPrefix)
		return nil, nil
	}
	literal, isLiteral := value.(*ast.CompositeLit)
	if !isLiteral {
		report.Reportf(pass, value.Pos(), "%s is no composite literal, so the rule cannot read the kinds it names", census)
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

// kind is one ChangeKind constant of a non-test file: its name where it is declared, and its
// object.
type kind struct {
	name   *ast.Ident
	object *types.Const
}

// declaredKinds is each constant of a top-level const declaration of source whose name starts
// ChangeKind, in source order. A constant declared with no value of its own, or with a value that
// is no string literal, is reported at its name.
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

// kindNamed is the kind an entry of the census names, an identifier of one of kinds, or nil.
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

// censusValue is the value a file of the pass declares the package-level changeKinds with, or
// nil.
func censusValue(pass *analysis.Pass) ast.Expr {
	variable, _ := pass.Pkg.Scope().Lookup(census).(*types.Var)
	if variable == nil {
		return nil
	}
	for _, file := range pass.Files {
		for _, declaration := range file.Decls {
			general, isGeneral := declaration.(*ast.GenDecl)
			if !isGeneral || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value, isValue := spec.(*ast.ValueSpec)
				if !isValue || len(value.Names) != len(value.Values) {
					continue
				}
				for index, name := range value.Names {
					if pass.TypesInfo.Defs[name] == variable {
						return value.Values[index]
					}
				}
			}
		}
	}
	return nil
}
