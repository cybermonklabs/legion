package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func (r *reader) readRefusals(files []*ast.File) {
	for _, name := range r.fixedWriters() {
		for _, n := range r.named[name] {
			if n.api {
				n.inherits = true
			}
		}
	}
	r.readMatchers()
	for {
		r.refusalVars = maps.Clone(r.mappedVars)
		if len(r.notFound) > 0 {
			r.refusalVars[notFoundName] = r.notFound
		}
		r.readRefusalVars(files)
		for _, n := range r.all {
			n.refusals = r.madeBy(n)
		}
		changed := false
		for _, n := range r.all {
			if !n.inherits && n.api && r.constructs(n) {
				n.inherits, changed = true, true
			}
			if n.unwraps == "" {
				continue
			}
			for _, refusal := range n.refusals {
				for _, each := range refusal.codes {
					if !slices.Contains(r.mappedTypes[n.unwraps], each) {
						r.mappedTypes[n.unwraps] = append(r.mappedTypes[n.unwraps], each)
						changed = true
					}
				}
			}
		}
		changed = r.mapMatches() || changed
		if !changed {
			return
		}
	}
}

func (r *reader) fixedWriters() []string {
	writers := slices.Clone(fixedWriters)
	for _, name := range r.errorWriters {
		for _, writer := range r.named[name] {
			if writer.api && !slices.ContainsFunc(writer.paramTypes, isErrorType) {
				writers = append(writers, name)
			}
		}
	}
	return writers
}

func (r *reader) readRefusalVars(files []*ast.File) {
	for changed := true; changed; {
		changed = false
		add := func(key string, codes []code, noRows bool) {
			if merged := unionCodes(slices.Clone(r.refusalVars[key]), codes); len(merged) > len(r.refusalVars[key]) {
				r.refusalVars[key], changed = merged, true
			}
			if noRows && len(codes) > 0 && !r.noRowsHeld[key] {
				r.noRowsHeld[key], changed = true, true
			}
		}
		for _, file := range files {
			for _, declared := range file.Decls {
				general, ok := declared.(*ast.GenDecl)
				if !ok || general.Tok != token.VAR {
					continue
				}
				for _, spec := range general.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok || len(value.Names) != len(value.Values) {
						continue
					}
					for index, name := range value.Names {
						variable, ok := r.pass.TypesInfo.Defs[name].(*types.Var)
						if !ok {
							continue
						}
						var codes []code
						noRows := false
						for _, refusal := range r.madeIn(nil, value.Values[index]) {
							codes = unionCodes(codes, refusal.codes)
							noRows = noRows || refusal.read
						}
						add(objectKey(variable), codes, noRows)
					}
				}
			}
		}
		for name, held := range r.sentinels {
			if packageOf(name) != apiPath {
				codes, noRows := r.declaredCodes(held.pkg, held.from)
				add(name, codes, noRows)
			}
		}
	}
}

func (r *reader) madeBy(n *node) []made {
	if n.api {
		return append(r.madeIn(n, n.body), r.sinkMade(n)...)
	}
	if n.fn == nil {
		return nil
	}
	var refusals []made
	for _, site := range n.fn.Function.Census {
		name := n.fn.Package.Strings[site.Name]
		var codes []code
		read := false
		switch site.Kind {
		case program.ErrorLiteral, program.ErrorConversion:
			codes = r.mappedTypes[name]
		case program.ErrorVar:
			if !r.readsNotFound(n, name) {
				codes, read = r.refusalVars[name], r.holdsNoRows(name)
			}
		}
		var kept []code
		for _, each := range codes {
			if each.refuses() && !slices.Contains(kept, each) {
				kept = append(kept, each)
			}
		}
		if len(kept) > 0 {
			refusals = append(refusals, made{codes: kept, param: -1, read: read})
		}
	}
	return append(refusals, r.sinkMade(n)...)
}

type codeRef struct {
	codes []code
	param int
	skip  bool
	read  bool
}

func (c codeRef) withStatus(status int) codeRef {
	codes := make([]code, len(c.codes))
	for index, each := range c.codes {
		if each.key() != "" {
			each.status = status
		}
		codes[index] = each
	}
	c.codes = codes
	return c
}

func (r *reader) madeIn(n *node, root ast.Node) []made {
	info := r.pass.TypesInfo
	excluded := map[*ast.Ident]bool{}
	exclude := func(expression ast.Expr) {
		switch e := ast.Unparen(expression).(type) {
		case *ast.Ident:
			excluded[e] = true
		case *ast.SelectorExpr:
			excluded[e.Sel] = true
		case *ast.UnaryExpr:
			if ident, ok := ast.Unparen(e.X).(*ast.Ident); ok {
				excluded[ident] = true
			}
		}
	}
	ast.Inspect(root, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.BinaryExpr:
			if x.Op == token.EQL || x.Op == token.NEQ {
				exclude(x.X)
				exclude(x.Y)
			}
		case *ast.CaseClause:
			for _, expression := range x.List {
				exclude(expression)
			}
		case *ast.CallExpr:
			fn := r.calledFunc(x)
			if fn != nil && fn.Pkg().Path() == "errors" && (fn.Name() == "Is" || fn.Name() == "As") {
				for _, argument := range x.Args {
					exclude(argument)
				}
			}
			for _, argument := range program.Printed(info, x, fn) {
				exclude(argument)
			}
		}
		return true
	})
	var refusals []made
	record := func(at token.Pos, ref codeRef) {
		if ref.skip {
			return
		}
		var codes []code
		for _, each := range ref.codes {
			if each.refuses() && !slices.Contains(codes, each) {
				codes = append(codes, each)
			}
		}
		if len(codes) > 0 || ref.param >= 0 {
			refusals = append(refusals, made{at: at, codes: codes, param: ref.param, read: ref.read})
		}
	}
	ast.Inspect(root, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CompositeLit:
			if ref, ok := r.literalRefusal(n, x); ok {
				record(x.Pos(), ref)
			}
		case *ast.UnaryExpr:
			if ident, ok := ast.Unparen(x.X).(*ast.Ident); ok && x.Op == token.AND && !excluded[ident] {
				if variable, ok := info.Uses[ident].(*types.Var); ok && !packageLevel(variable) {
					if named := namedOf(variable.Type()); named != nil && types.Identical(variable.Type(), named) {
						if codes, mapped := r.mappedTypes[objectKey(named.Obj())]; mapped {
							record(x.Pos(), codeRef{codes: codes, param: -1})
						} else if objectKey(named.Obj()) == apiErrorName {
							record(x.Pos(), codeRef{codes: []code{unreadable}, param: -1})
						}
					}
				}
			}
		case *ast.Ident:
			if variable, ok := info.Uses[x].(*types.Var); ok && !excluded[x] {
				if key := objectKey(variable); packageLevel(variable) && !r.readsNotFound(n, key) {
					if codes, refusal := r.refusalVars[key]; refusal {
						record(x.Pos(), codeRef{codes: codes, param: -1, read: r.holdsNoRows(key)})
					}
				}
			}
		case *ast.CallExpr:
			fn := r.calledFunc(x)
			if fn == nil {
				if name := r.typeName(x.Fun); name != nil {
					if codes, ok := r.mappedTypes[objectKey(name)]; ok {
						record(x.Pos(), codeRef{codes: codes, param: -1})
					}
				}
				return true
			}
			if predicate := r.accessPredicate(x); predicate != "" {
				record(x.Pos(), codeRef{codes: []code{{access: predicate, status: http.StatusNotFound}}, param: -1})
				return true
			}
			if callee := r.byObject[fn.Origin()]; callee != nil && callee.inherits {
				for _, inherited := range callee.refusals {
					if inherited.param < 0 {
						record(x.Pos(), codeRef{codes: inherited.codes, param: -1, read: inherited.read && !inherited.sink})
					} else if inherited.param < len(x.Args) {
						record(x.Pos(), r.classify(n, x.Args[inherited.param]))
					}
				}
			}
		}
		return true
	})
	return refusals
}

func (r *reader) literalRefusal(n *node, literal *ast.CompositeLit) (codeRef, bool) {
	if literal.Type == nil {
		return codeRef{}, false
	}
	name := r.typeName(literal.Type)
	if name == nil {
		return codeRef{}, false
	}
	if objectKey(name) == apiErrorName {
		for _, element := range literal.Elts {
			pair, ok := element.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if key, isIdent := pair.Key.(*ast.Ident); isIdent && key.Name == "code" {
				return r.classify(n, pair.Value), true
			}
		}
		return codeRef{}, false
	}
	if codes, ok := r.mappedTypes[objectKey(name)]; ok {
		return codeRef{codes: codes, param: -1}, true
	}
	return codeRef{}, false
}

func (r *reader) classify(n *node, expression ast.Expr) codeRef {
	if variable := r.objectVar(expression); variable != nil {
		if each, ok := r.codeOf(variable); ok {
			return codeRef{codes: []code{each}, param: -1}
		}
		if n != nil {
			if index := slices.Index(n.params, variable); index >= 0 {
				return codeRef{param: index}
			}
		}
	}
	if selector, ok := ast.Unparen(expression).(*ast.SelectorExpr); ok && n != nil && n.api {
		if base := r.objectVar(selector.X); base != nil && r.constructed(n, base) {
			return codeRef{skip: true, param: -1}
		}
	}
	return codeRef{codes: []code{unreadable}, param: -1}
}

func (r *reader) constructed(n *node, local *types.Var) bool {
	found := false
	ast.Inspect(n.body, func(visited ast.Node) bool {
		assign, ok := visited.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != len(assign.Rhs) {
			return !found
		}
		for index, target := range assign.Lhs {
			ident, ok := target.(*ast.Ident)
			if !ok || (r.pass.TypesInfo.Defs[ident] != local && r.pass.TypesInfo.Uses[ident] != local) {
				continue
			}
			if c, ok := ast.Unparen(assign.Rhs[index]).(*ast.CallExpr); ok {
				if fn := r.calledFunc(c); fn != nil {
					if callee := r.byObject[fn.Origin()]; callee != nil && callee.inherits {
						found = true
					}
				}
			}
		}
		return !found
	})
	return found
}

func (r *reader) constructs(n *node) bool {
	if n.object == nil || len(n.refusals) == 0 {
		return false
	}
	results := n.object.Signature().Results()
	errorAt := -1
	for index := range results.Len() {
		if isErrorType(results.At(index).Type()) {
			errorAt = index
		}
	}
	if errorAt < 0 {
		return false
	}
	returns, every := 0, true
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			returns++
			if len(x.Results) != results.Len() || !r.refusalExpression(n, x.Results[errorAt]) {
				every = false
			}
		}
		return every
	})
	return every && returns > 0
}

func (r *reader) refusalExpression(n *node, expression ast.Expr) bool {
	switch e := ast.Unparen(expression).(type) {
	case *ast.UnaryExpr:
		return e.Op == token.AND && r.refusalExpression(n, e.X)
	case *ast.CompositeLit:
		ref, ok := r.literalRefusal(n, e)
		return ok && !ref.skip && (ref.param >= 0 || slices.ContainsFunc(ref.codes, code.refuses))
	case *ast.CallExpr:
		fn := r.calledFunc(e)
		if fn == nil {
			name := r.typeName(e.Fun)
			if name == nil {
				return false
			}
			_, mapped := r.mappedTypes[objectKey(name)]
			return mapped
		}
		callee := r.byObject[fn.Origin()]
		return callee != nil && callee.inherits
	case *ast.Ident, *ast.SelectorExpr:
		variable := r.objectVar(e)
		if !packageLevel(variable) {
			return false
		}
		_, refusal := r.refusalVars[objectKey(variable)]
		return refusal
	}
	return false
}
