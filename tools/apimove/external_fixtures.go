package main

import (
	"go/ast"
	"path/filepath"
	"slices"
)

type externalServerFixtures struct {
	coreTypes map[*ast.SelectorExpr]bool
	literals  []*ast.CompositeLit
	news      []*ast.CallExpr
	stateArgs []ast.Expr
}

func (rw *rewriter) externalServerFixtures(root, filename string, file *ast.File, imports []externalImport, bindings externalShadows) externalServerFixtures {
	fixtures := externalServerFixtures{coreTypes: map[*ast.SelectorExpr]bool{}}
	server := rw.p.types.Scope().Lookup("ServerForTest")
	if !rw.movingServer() || rw.dest[rw.p.declOf(server)] != "api" {
		return fixtures
	}
	apiSelector := func(expr ast.Expr, name string) *ast.SelectorExpr {
		sel, ok := ast.Unparen(expr).(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != name {
			return nil
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || bindings.shadowed(id.Name, id.Pos()) || !slices.ContainsFunc(imports, func(imp externalImport) bool {
			return imp.alias == id.Name
		}) {
			return nil
		}
		return sel
	}
	routeTests := filename == filepath.Join(root, "tests", "routes", "route_callers_test.go")
	for _, decl := range file.Decls {
		fn, _ := decl.(*ast.FuncDecl)
		coreCallbacks := routeTests && fn != nil && (fn.Name.Name == "TestRegisterRefusesARouteWithNoCallerRule" || fn.Name.Name == "TestEveryKindStatesTheFactsTheRouterReadsOfIt")
		gateCallbacks := routeTests && fn != nil && fn.Name.Name == "callerRuleAdmits"
		for node := range ast.Preorder(decl) {
			switch n := node.(type) {
			case *ast.SelectorExpr:
				if coreCallbacks && apiSelector(n, "ServerForTest") != nil {
					fixtures.coreTypes[n] = true
				}
			case *ast.CompositeLit:
				if !coreCallbacks && n.Type != nil && len(n.Elts) == 0 && apiSelector(n.Type, "ServerForTest") != nil {
					fixtures.literals = append(fixtures.literals, n)
				}
			case *ast.CallExpr:
				if name, ok := n.Fun.(*ast.Ident); ok && name.Name == "new" && !bindings.shadowed("new", name.Pos()) && len(n.Args) == 1 && apiSelector(n.Args[0], "ServerForTest") != nil {
					fixtures.news = append(fixtures.news, n)
				}
				if gateCallbacks && len(n.Args) > 0 && isTestGateCallback(n.Fun, apiSelector) {
					fixtures.stateArgs = append(fixtures.stateArgs, n.Args[0])
				}
			}
		}
	}
	return fixtures
}

func isTestGateCallback(expr ast.Expr, apiSelector func(ast.Expr, string) *ast.SelectorExpr) bool {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr.Name == "gate"
	case *ast.CallExpr:
		return apiSelector(expr.Fun, "CallerKindFactsScopeRefusesForTest") != nil
	}
	return false
}

func (f externalServerFixtures) usesCore() bool {
	return len(f.coreTypes)+len(f.literals)+len(f.news) != 0
}

func (f externalServerFixtures) shadowed(alias string, bindings externalShadows) bool {
	return slices.ContainsFunc(f.literals, func(lit *ast.CompositeLit) bool { return bindings.shadowed(alias, lit.Pos()) }) ||
		slices.ContainsFunc(f.news, func(call *ast.CallExpr) bool { return bindings.shadowed(alias, call.Pos()) })
}

func (f externalServerFixtures) apply(r *fileRenderer, alias string) {
	state := "Server: &" + qualified(alias, "Server") + "{}"
	for _, literal := range f.literals {
		pos := r.offset(literal.Lbrace + 1)
		r.replace(pos, pos, state)
	}
	for _, call := range f.news {
		start, end := r.offset(call.Args[0].Pos()), r.offset(call.Args[0].End())
		r.replace(r.offset(call.Pos()), r.offset(call.End()), "&"+string(r.file.src[start:end])+"{"+state+"}")
	}
}
