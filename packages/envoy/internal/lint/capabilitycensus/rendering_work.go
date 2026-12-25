package capabilitycensus

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const renderingWorkAdvice = "the installers' walks leave out a method that renders or unwraps a value where a call runs it by " +
	"dispatch, so such a method does no work another request can share: do the work in a function the write calls, and leave " +
	"the method to render what it is handed"

func renderingWorkFaults(pass *analysis.Pass) {
	if !report.InModule(pass.Pkg.Path()) || strings.HasSuffix(pass.Pkg.Name(), "test") {
		return
	}
	w := &sharedWork{pass: pass, runners: map[*types.Func]runnerKind{}, wrappers: map[*types.Func]bool{}}
	w.readRunners()
	for _, file := range pass.Files {
		if isTestFile(pass, file) {
			continue
		}
		for _, declared := range file.Decls {
			decl, ok := declared.(*ast.FuncDecl)
			if !ok || decl.Body == nil || decl.Recv == nil {
				continue
			}
			fn, ok := pass.TypesInfo.Defs[decl.Name].(*types.Func)
			if !ok || !program.Rendering(fn) {
				continue
			}
			name := pass.Pkg.Name() + "." + astread.FuncName(decl)
			ast.Inspect(decl.Body, func(visited ast.Node) bool {
				if what := w.renderingWork(visited); what != "" {
					report.Reportf(pass, visited.Pos(), "%s: %s: a method that renders or unwraps a value %s: %s", checkRule, name, what,
						renderingWorkAdvice)
				}
				return true
			})
		}
	}
}

func (w *sharedWork) renderingWork(visited ast.Node) string {
	info := w.pass.TypesInfo
	switch x := visited.(type) {
	case *ast.GoStmt:
		return "starts a goroutine"
	case *ast.SendStmt:
		switch value := info.TypeOf(x.Value); {
		case funcTyped(value):
			return "sends a func value on " + types.ExprString(x.Chan) + ", for whatever receives it to run"
		case contextual(value):
			return "sends a context on " + types.ExprString(x.Chan) + ", outside its locals"
		}
	case *ast.AssignStmt:
		for index, target := range x.Lhs {
			if !w.local(target) && (contextual(info.TypeOf(target)) || contextual(assignedType(info, x, index))) {
				return "stores a context in " + types.ExprString(target) + ", outside its locals"
			}
		}
	case *ast.CallExpr:
		fn := calledIn(info, x)
		switch {
		case fn != nil && (w.runners[fn.Origin()] != 0 || w.wrappers[fn.Origin()]):
			return "calls a shared runner, " + types.ExprString(x.Fun)
		case info.Types[x.Fun].IsType() || info.Types[x.Fun].IsBuiltin():
			return ""
		case fn != nil && (fn.Pkg() == nil || fn.Pkg().Path() == "context" || report.InModule(fn.Pkg().Path())):
			return ""
		}
		for _, argument := range x.Args {
			if contextual(info.TypeOf(argument)) {
				return "hands a context to " + types.ExprString(x.Fun) + ", a call outside the module or through a value the census does not follow"
			}
		}
	}
	return ""
}

func (w *sharedWork) local(target ast.Expr) bool {
	ident, ok := ast.Unparen(target).(*ast.Ident)
	if !ok {
		return false
	}
	if ident.Name == "_" {
		return true
	}
	variable, ok := w.pass.TypesInfo.ObjectOf(ident).(*types.Var)
	return ok && !packageLevel(variable) && !variable.IsField()
}

func assignedType(info *types.Info, assign *ast.AssignStmt, index int) types.Type {
	if len(assign.Lhs) == len(assign.Rhs) {
		return info.TypeOf(assign.Rhs[index])
	}
	if tuple, ok := info.TypeOf(assign.Rhs[0]).(*types.Tuple); ok && index < tuple.Len() {
		return tuple.At(index).Type()
	}
	return nil
}
