// Package judgelayers holds what routeLayerTable (internal/dispatch/api/route_layers.go), the one
// ordered list of the layers a route's request meets, cannot hold itself: that routeLayers
// (internal/dispatch/api/server.go) wraps a route's handler in the table's layers alone, and that
// judgeStep (internal/dispatch/api/capability_judge.go) judges a step by the table's judges alone.
// The table holds each layer's order and condition once, and a Go test of package api holds that
// both loops read it alike (TestEachRoutesStepIsJudgedByTheLayersItsRequestMeets); a layer either
// function applied outside its loop would be in neither the table nor that test.
//
// The rule reads package api's non-test files. In routeLayers, handler is assigned only by its
// definition from the route's Handler and by the table loop's call of a row's wrap, and returned as
// it is. In judgeStep, each call but the table loop's calls of a row's applies and judge is one
// JudgeStepCalls names, with why it judges no layer.
package judgelayers

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports, in package api, a layer routeLayers applies or judgeStep judges outside
// routeLayerTable.
var Analyzer = &analysis.Analyzer{
	Name: "judgelayers",
	Doc: "reports, in internal/dispatch/api, a layer routeLayers wraps a route's handler in outside routeLayerTable's loop, " +
		"and a call judgeStep makes outside that table's applies and judge that judgelayers.JudgeStepCalls does not name",
	Run: func(pass *analysis.Pass) (any, error) { return nil, run(pass) },
}

// JudgeStepCalls is each call judgeStep makes besides its table loop's calls of a row's applies and
// judge, by the name the rule reads it by (calleeName), with why it judges no layer.
var JudgeStepCalls = map[string]string{
	"judge":                   "the route's judge, which runs the handler's own rules once every layer has let the step through",
	"refused":                 "the carry helper that answers a refusal as the step's denial, or from 500 up as the check's own failure",
	"inputRefused":            "the carry helper that answers the decoder's refusal of the call's body at-call INPUT_REFUSED, or from 500 up as the check's own failure",
	"server.handlerRefusalOf": "the carry helpers' read of the status, the code and the words the call answers a refusal with",
	"errors.As":               "inputRefused's read of the body member a refusal of the body names",
	"errors.Is":               "the read of the judge's answer that a target is missing or unreadable (errStepTargetUnreadable)",
	"deniedStep":              "the verdict of a step a layer or the judge refuses",
	"inputRefusedStep":        "the verdict of a step whose body the decoder refuses",
	"unreadableTargetStep":    "the verdict of a step whose target is missing or one the caller cannot read",
	"atCallStep":              "the verdict of a step that meets a rule the check cannot judge",
	"allowedStep":             "the verdict of a step that no layer and not the judge refuses",
	"fmt.Errorf":              "the check's own failure: a verdict no constructor made, or a judge that answers both a rule at call and an error",
}

const (
	layersName = "server.routeLayers"
	judgeName  = "server.judgeStep"
	tableName  = "routeLayerTable"
	// rowType is the type of the table's rows.
	rowType = "routeLayer"
)

func run(pass *analysis.Pass) error {
	if pass.Pkg.Path() != routes.APIPackage {
		return nil
	}
	var layers, judgeStep *ast.FuncDecl
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		for _, declared := range file.Decls {
			fn, ok := declared.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			switch astread.FuncName(fn) {
			case layersName:
				layers = fn
			case judgeName:
				judgeStep = fn
			}
		}
	}
	if layers == nil || judgeStep == nil {
		report.Absence(pass, token.NoPos, "package api declares no %s or no %s, so the rule cannot tell that a step is judged by the layers a request meets: point the rule at the functions that apply the layers and judge a step", layersName, judgeName)
		return nil
	}
	checkLayers(pass, layers)
	checkJudgeStep(pass, judgeStep)
	return nil
}

// checkLayers reports each assignment of handler in routeLayers but its definition from the route's
// Handler and the table loop's call of a row's wrap, and each return of anything but handler.
func checkLayers(pass *analysis.Pass, fn *ast.FuncDecl) {
	loop := tableLoop(pass, fn.Body)
	if loop == nil {
		report.Reportf(pass, fn.Name.Pos(), "routeLayers wraps the handler from no loop over %s: wrap it in each row that applies to the route, from the last row out", tableName)
		return
	}
	ast.Inspect(fn.Body, func(visited ast.Node) bool {
		switch node := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			if len(node.Lhs) != len(node.Rhs) {
				return true
			}
			for index, target := range node.Lhs {
				value := node.Rhs[index]
				switch {
				case !isHandler(target):
				case within(loop, node) && rowCall(pass, value) == "wrap":
				case !within(loop, node) && node.Tok == token.DEFINE && routeHandler(pass, value):
				default:
					report.Reportf(pass, value.Pos(), "routeLayers assigns handler from %s, which is no row's wrap in %s's loop: make the layer a row of %s", types.ExprString(value), tableName, tableName)
				}
			}
		case *ast.ReturnStmt:
			if len(node.Results) == 1 && !isHandler(node.Results[0]) {
				report.Reportf(pass, node.Results[0].Pos(), "routeLayers returns %s, not the handler %s's loop wrapped: make the layer a row of %s", types.ExprString(node.Results[0]), tableName, tableName)
			}
		}
		return true
	})
}

// checkJudgeStep reports each call judgeStep makes, but the table loop's calls of a row's applies
// and judge, that JudgeStepCalls does not name.
func checkJudgeStep(pass *analysis.Pass, fn *ast.FuncDecl) {
	loop := tableLoop(pass, fn.Body)
	if loop == nil {
		report.Reportf(pass, fn.Name.Pos(), "judgeStep judges a step from no loop over %s: run the judge of each row that applies to the route, in the table's order", tableName)
		return
	}
	ast.Inspect(fn.Body, func(visited ast.Node) bool {
		call, ok := visited.(*ast.CallExpr)
		if !ok {
			return true
		}
		if field := rowCall(pass, call); within(loop, call) && (field == "applies" || field == "judge") {
			return true
		}
		name := calleeName(pass, call.Fun)
		if _, named := JudgeStepCalls[name]; name != "" && !named {
			report.Reportf(pass, call.Pos(), "judgeStep calls %s, which judgelayers.JudgeStepCalls does not name: judge a layer's rule in its row's judge in %s, or name the call in JudgeStepCalls with why it judges no layer", name, tableName)
		}
		return true
	})
}

// tableLoop is the first loop of body whose header (a range's operand, or a for statement's init,
// condition or post statement) names the package's routeLayerTable, or nil.
func tableLoop(pass *analysis.Pass, body *ast.BlockStmt) ast.Stmt {
	var loop ast.Stmt
	ast.Inspect(body, func(visited ast.Node) bool {
		if loop != nil {
			return false
		}
		var header []ast.Node
		switch node := visited.(type) {
		case *ast.RangeStmt:
			header = []ast.Node{node.X}
		case *ast.ForStmt:
			header = []ast.Node{node.Init, node.Cond, node.Post}
		default:
			return true
		}
		for _, part := range header {
			if part != nil && namesTable(pass, part) {
				loop = visited.(ast.Stmt)
			}
		}
		return loop == nil
	})
	return loop
}

// namesTable is whether node names the package-level routeLayerTable.
func namesTable(pass *analysis.Pass, node ast.Node) bool {
	named := false
	ast.Inspect(node, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && ident.Name == tableName {
			if object := pass.TypesInfo.Uses[ident]; object != nil && object.Parent() == pass.Pkg.Scope() {
				named = true
			}
		}
		return !named
	})
	return named
}

// within is whether node lies inside loop.
func within(loop ast.Stmt, node ast.Node) bool {
	return loop.Pos() <= node.Pos() && node.End() <= loop.End()
}

// isHandler is whether expression is the identifier handler.
func isHandler(expression ast.Expr) bool {
	ident, ok := ast.Unparen(expression).(*ast.Ident)
	return ok && ident.Name == "handler"
}

// rowCall is the field of a table row that expression calls (a row's "applies", "wrap" or
// "judge"), or "".
func rowCall(pass *analysis.Pass, expression ast.Expr) string {
	call, ok := ast.Unparen(expression).(*ast.CallExpr)
	if !ok {
		return ""
	}
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || typeName(pass.TypesInfo.TypeOf(selector.X)) != rowType {
		return ""
	}
	return selector.Sel.Name
}

// routeHandler is whether expression is a route's Handler field.
func routeHandler(pass *analysis.Pass, expression ast.Expr) bool {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "Handler" && typeName(pass.TypesInfo.TypeOf(selector.X)) == "apiRoute"
}

// calleeName is the name of the function fun calls, as JudgeStepCalls names it: "Func" or
// "Recv.Method" for one of package api and "pkg.Func" or "pkg.Recv.Method" for one of another
// package, a variable's or a parameter's name for a func value it holds, "Type.field" for a
// struct field's, and the expression itself for any other func value. It is "" for a conversion
// and a builtin, which run no rule, and for a function literal, whose own calls the rule reads.
func calleeName(pass *analysis.Pass, fun ast.Expr) string {
	fun = ast.Unparen(fun)
	if pass.TypesInfo.Types[fun].IsType() {
		return ""
	}
	var object types.Object
	switch fun := fun.(type) {
	case *ast.FuncLit:
		return ""
	case *ast.Ident:
		object = pass.TypesInfo.Uses[fun]
	case *ast.SelectorExpr:
		if selection, ok := pass.TypesInfo.Selections[fun]; ok {
			object = selection.Obj()
			if field, ok := object.(*types.Var); ok && field.IsField() {
				return typeName(selection.Recv()) + "." + field.Name()
			}
		} else {
			object = pass.TypesInfo.Uses[fun.Sel]
		}
	}
	switch object := object.(type) {
	case *types.Builtin:
		return ""
	case *types.Var:
		return object.Name()
	case *types.Func:
		name := object.Name()
		if receiver := object.Signature().Recv(); receiver != nil {
			name = typeName(receiver.Type()) + "." + name
		}
		if object.Pkg() != nil && object.Pkg() != pass.Pkg {
			name = object.Pkg().Name() + "." + name
		}
		return name
	}
	return types.ExprString(fun)
}

// typeName is the name of a named type, or of the named type a pointer points to, and "" for any
// other type.
func typeName(typ types.Type) string {
	if pointer, ok := types.Unalias(typ).(*types.Pointer); ok {
		typ = pointer.Elem()
	}
	if named, ok := types.Unalias(typ).(*types.Named); ok {
		return named.Obj().Name()
	}
	return ""
}
