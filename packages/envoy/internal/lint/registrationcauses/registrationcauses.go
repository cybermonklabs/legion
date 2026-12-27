// Package registrationcauses holds the rule of the listener's registration refusal causes
// (cmd/listener), read from the listener's non-test files with their full types.
//
// Every constant of type registrationRefusal that the listener declares, at any scope, is an
// element of registrationRefusalCauses, the cause labels of envoy_registrations_refused_total, and
// every element of that list is an identifier of such a constant. No two elements hold one value,
// and none holds other, the label the counter keeps for a cause outside the list. A constant
// expression of the type whose value no listed constant holds, and a conversion or sum that makes a
// value of the type from a value that is no constant, are reported too. So the list holds every
// cause the code declares or writes as a constant. A value of the type made at run time in another
// way, as by a generic function or by decoding, is no element of it, and the counter counts it as
// other.
//
// Each report names the file and line as they stand on disk, whatever a //line directive says of
// them: nogo's config keeps this rule to the module's own files by the name a report gives.
//
// TestTheRefusalCausesAreTheDocsList (cmd/listener) holds docs/architecture.md's list of
// registration refusals to registrationRefusalCauses.
package registrationcauses

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name: "registrationcauses",
	Doc:  "reports, in cmd/listener, a registrationRefusal constant of a non-test file, at any scope, that registrationRefusalCauses does not name, an element of that list that is no identifier of such a constant, that repeats a value or that holds other, and a cause written as a constant outside the list or made from a value that is no constant",
	Run:  run,
}

const (
	listenerPackage = report.ModulePath + "/cmd/listener"
	causeType       = "registrationRefusal"
	census          = "registrationRefusalCauses"
	unlisted        = "other"
)

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != listenerPackage {
		return nil, nil
	}
	var files []*ast.File
	for _, file := range pass.Files {
		if !test(pass, file.Pos()) {
			files = append(files, file)
		}
	}
	cause, _ := pass.Pkg.Scope().Lookup(causeType).(*types.TypeName)
	if cause == nil {
		report.Absence(pass, token.NoPos, "the listener declares no type %s, so the rule reads no refusal cause", causeType)
		return nil, nil
	}
	value := astread.Value(files, census)
	if value == nil {
		report.Absence(pass, token.NoPos, "no non-test file of the listener declares %s with a value, so nothing holds the causes envoy_registrations_refused_total labels", census)
		return nil, nil
	}
	literal, isLiteral := astread.Composite(pass, value, census, "the causes it names")
	if !isLiteral {
		return nil, nil
	}
	declared := map[*types.Const]*ast.Ident{}
	for name, object := range pass.TypesInfo.Defs {
		if declaredCause, isConst := object.(*types.Const); isConst && types.Identical(declaredCause.Type(), cause.Type()) && !test(pass, name.Pos()) {
			declared[declaredCause] = name
		}
	}

	listed := map[*types.Const]bool{}
	values := map[string]bool{}
	for _, element := range literal.Elts {
		identifier, isIdentifier := element.(*ast.Ident)
		var object *types.Const
		if isIdentifier {
			object, _ = pass.TypesInfo.Uses[identifier].(*types.Const)
		}
		if declared[object] == nil {
			reportf(pass, element.Pos(), "an element of %s that is no identifier of a %s constant of the listener's non-test files: name each cause by its constant", census, causeType)
			continue
		}
		listed[object] = true
		value := constant.StringVal(object.Val())
		if value == unlisted {
			reportf(pass, element.Pos(), "%s holds %q, the label envoy_registrations_refused_total keeps for a cause outside %s: give the cause a value of its own", object.Name(), value, census)
		}
		if values[value] {
			reportf(pass, element.Pos(), "%s holds %q, which an earlier element of %s holds: two causes under one label cannot be told apart", object.Name(), value, census)
		}
		values[value] = true
	}
	for object, name := range declared {
		if !listed[object] {
			reportf(pass, name.Pos(), "%s is a refusal cause that %s does not name, so envoy_registrations_refused_total has no label for it and the docs list is never held to it: add it to %s",
				name.Name, census, census)
		}
	}

	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.GenDecl:
				return node.Tok != token.CONST
			case *ast.CompositeLit:
				return node != literal
			case *ast.AssignStmt:
				if node.Tok == token.ADD_ASSIGN && len(node.Lhs) == 1 && types.Identical(pass.TypesInfo.TypeOf(node.Lhs[0]), cause.Type()) {
					reportf(pass, node.Pos(), "a sum that makes a %s from a value that is no constant, so no list can hold the cause it counts: count each cause by a constant %s names", causeType, census)
					return false
				}
				return true
			case ast.Expr:
				return causeExpression(pass, node, cause.Type(), listed, values)
			}
			return true
		})
	}
	return nil, nil
}

func reportf(pass *analysis.Pass, at token.Pos, format string, args ...any) {
	if site, ok := report.SiteOf(pass, at); !ok || report.At(pass, site, format, args...) != nil {
		report.Reportf(pass, at, format, args...)
	}
}

func test(pass *analysis.Pass, at token.Pos) bool {
	return strings.HasSuffix(pass.Fset.File(at).Name(), "_test.go")
}

func causeExpression(pass *analysis.Pass, expression ast.Expr, cause types.Type, listed map[*types.Const]bool, values map[string]bool) bool {
	typed, ok := pass.TypesInfo.Types[expression]
	if !ok || !types.Identical(typed.Type, cause) {
		return true
	}
	if typed.Value != nil {
		if identifier, isIdentifier := expression.(*ast.Ident); isIdentifier {
			if object, isConst := pass.TypesInfo.Uses[identifier].(*types.Const); isConst && listed[object] {
				return false
			}
		}
		if typed.Value.Kind() != constant.String || !values[constant.StringVal(typed.Value)] {
			reportf(pass, expression.Pos(), "%s, a refusal cause written as %s, is the value of no constant %s names, so envoy_registrations_refused_total has no label for it and the docs list is never held to it: declare it as a constant and add it to %s",
				typed.Value.ExactString(), types.ExprString(expression), census, census)
		}
		return false
	}
	switch expression := ast.Unparen(expression).(type) {
	case *ast.CallExpr:
		if conversion := pass.TypesInfo.Types[expression.Fun]; conversion.IsType() && len(expression.Args) == 1 && !types.Identical(pass.TypesInfo.TypeOf(expression.Args[0]), cause) {
			reportf(pass, expression.Pos(), "%s makes a %s from a value that is no constant, so no list can hold the cause it counts: count each cause by a constant %s names", types.ExprString(expression), causeType, census)
			return false
		}
	case *ast.BinaryExpr:
		if expression.Op == token.ADD {
			reportf(pass, expression.Pos(), "%s makes a %s from a value that is no constant, so no list can hold the cause it counts: count each cause by a constant %s names", types.ExprString(expression), causeType, census)
			return false
		}
	}
	return true
}
