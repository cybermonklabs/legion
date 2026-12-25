package registrationrefusals

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const (
	causeType = "registrationRefusal"
	census    = "registrationRefusalCauses"
)

func checkCauses(pass *analysis.Pass, files []*ast.File) {
	cause := typeNamed(pass, causeType)
	if cause == nil {
		report.Absence(pass, token.NoPos, "the listener declares no type %s, so the rule reads no refusal cause", causeType)
		return
	}
	value := astread.Value(files, census)
	if value == nil {
		report.Absence(pass, token.NoPos, "no non-test file of the listener declares %s with a value, so nothing holds the causes envoy_registrations_refused_total labels", census)
		return
	}
	literal, isLiteral := astread.Composite(pass, value, census, "the causes it names")
	if !isLiteral {
		return
	}
	declared := map[*types.Const]*ast.Ident{}
	for _, file := range files {
		for _, declaration := range file.Decls {
			general, isGeneral := declaration.(*ast.GenDecl)
			if !isGeneral || general.Tok != token.CONST {
				continue
			}
			for _, spec := range general.Specs {
				for _, name := range spec.(*ast.ValueSpec).Names {
					if object, isConst := pass.TypesInfo.Defs[name].(*types.Const); isConst && types.Identical(object.Type(), cause.Type()) {
						declared[object] = name
					}
				}
			}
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
			report.Reportf(pass, element.Pos(), "an element of %s that is no identifier of a %s constant of the listener's non-test files: name each cause by its constant", census, causeType)
			continue
		}
		listed[object] = true
		values[constant.StringVal(object.Val())] = true
	}
	for object, name := range declared {
		if !listed[object] {
			report.Reportf(pass, name.Pos(), "%s is a refusal cause that %s does not name, so envoy_registrations_refused_total has no label for it and the docs list is never held to it: add it to %s",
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
					report.Reportf(pass, node.Pos(), "a sum that makes a %s from a value that is no constant, so no list can hold the cause it counts: count each cause by a constant %s names", causeType, census)
				}
				return true
			case ast.Expr:
				return causeExpression(pass, node, cause.Type(), values)
			}
			return true
		})
	}
}

func causeExpression(pass *analysis.Pass, expression ast.Expr, cause types.Type, values map[string]bool) bool {
	typed, ok := pass.TypesInfo.Types[expression]
	if !ok || !types.Identical(typed.Type, cause) {
		return true
	}
	if typed.Value != nil {
		if _, isIdentifier := expression.(*ast.Ident); isIdentifier {
			return false
		}
		if typed.Value.Kind() != constant.String || !values[constant.StringVal(typed.Value)] {
			report.Reportf(pass, expression.Pos(), "%s, a refusal cause written as %s, is the value of no constant %s names, so envoy_registrations_refused_total has no label for it and the docs list is never held to it: declare it as a constant and add it to %s",
				typed.Value.ExactString(), types.ExprString(expression), census, census)
		}
		return false
	}
	switch expression := ast.Unparen(expression).(type) {
	case *ast.CallExpr:
		if conversion := pass.TypesInfo.Types[expression.Fun]; conversion.IsType() && len(expression.Args) == 1 && !types.Identical(pass.TypesInfo.TypeOf(expression.Args[0]), cause) {
			report.Reportf(pass, expression.Pos(), "%s makes a %s from a value that is no constant, so no list can hold the cause it counts: count each cause by a constant %s names", types.ExprString(expression), causeType, census)
			return false
		}
	case *ast.BinaryExpr:
		if expression.Op == token.ADD {
			report.Reportf(pass, expression.Pos(), "%s makes a %s from a value that is no constant, so no list can hold the cause it counts: count each cause by a constant %s names", types.ExprString(expression), causeType, census)
			return false
		}
	}
	return true
}
