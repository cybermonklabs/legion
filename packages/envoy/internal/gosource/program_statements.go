package gosource

import (
	"go/ast"
	"go/constant"
	"go/types"
	"maps"
	"slices"
	"strings"
)

// Statements is how a reading finds the effect it seeks in calls that pass a statement. Slots
// holds, for each called function or method name, the position of the argument that is the
// statement; a function of the module that passes one of its parameters on to such an argument
// takes a statement at that parameter too, also where a struct's field holds the whole statement
// between the two. Always names the calls that have the effect whatever they pass. Judge reports
// whether a statement has the effect, from the constant text it holds, or the constant parts it is
// built from joined by " _ ". A statement of no known text, built from no parameter, has the effect.
type Statements struct {
	Slots  map[string]int
	Always []string
	Judge  func(text string) bool
}

type flow struct {
	fragments []string
	params    map[paramRef]route
}

// route is how a parameter reaches a text. A text can be reached by several.
type route uint8

const (
	// whole: the text is the parameter.
	whole route = 1 << iota
	// part: the text holds the parameter among others.
	part
	// stored: the text is a struct's field that was given the parameter whole. A field that is only
	// a part of a text is a value in it and no statement, so the parameter does not count there.
	stored
)

func (f *flow) merge(other flow) {
	f.fragments = append(f.fragments, other.fragments...)
	for ref, routes := range other.params {
		if f.params == nil {
			f.params = map[paramRef]route{}
		}
		f.params[ref] |= routes
	}
}

func (f flow) rerouted(to func(route) route) flow {
	params := map[paramRef]route{}
	for ref, routes := range f.params {
		if routes = to(routes); routes != 0 {
			params[ref] = routes
		}
	}
	f.params = params
	return f
}

func (f flow) asPart() flow {
	return f.rerouted(func(routes route) route {
		if routes&(whole|part) == 0 {
			return 0
		}
		return part
	})
}

func (f flow) inField() flow {
	return f.rerouted(func(routes route) route {
		if routes&(whole|stored) == 0 {
			return 0
		}
		return stored
	})
}

func (f flow) withoutParams() flow {
	f.params = nil
	return f
}

const flowDepth = 4

type flowKey struct {
	expr  ast.Expr
	depth int
}

func textual(t types.Type) bool {
	if t == nil || t == types.Typ[types.Invalid] {
		return true
	}
	if tuple, ok := t.(*types.Tuple); ok {
		for i := range tuple.Len() {
			if textual(tuple.At(i).Type()) {
				return true
			}
		}
		return false
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return u.Info()&types.IsString != 0 || u.Kind() == types.Invalid
	case *types.Slice:
		return textual(u.Elem())
	case *types.Array:
		return textual(u.Elem())
	case *types.Map:
		return textual(u.Key()) || textual(u.Elem())
	}
	return false
}

func stringTyped(t types.Type) bool {
	return types.Identical(t, types.Typ[types.String])
}

func (p *Program) flowOf(pkg *programPackage, expr ast.Expr, depth int) flow {
	key := flowKey{expr, depth}
	if f, ok := p.flows[key]; ok {
		return f
	}
	p.flows[key] = flow{}
	var f flow
	ast.Inspect(expr, func(node ast.Node) bool {
		sub, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		take := func(from flow) {
			if sub != ast.Unparen(expr) {
				from = from.asPart()
			}
			f.merge(from)
		}
		if value := pkg.info.Types[sub].Value; value != nil && value.Kind() == constant.String {
			f.fragments = append(f.fragments, constant.StringVal(value))
			return false
		}
		switch e := sub.(type) {
		case *ast.FuncLit:
			return false
		case *ast.IndexExpr:
			take(p.flowOf(pkg, e.X, depth))
			return false
		case *ast.SliceExpr:
			take(p.flowOf(pkg, e.X, depth))
			return false
		case *ast.Ident:
			obj := pkg.info.Uses[e]
			if obj == nil || !textual(obj.Type()) {
				return false
			}
			if ref, ok := p.params[obj]; ok {
				if stringTyped(obj.Type()) {
					take(flow{params: map[paramRef]route{ref: whole}})
				}
			} else if depth > 0 {
				shared := obj.Pkg() != nil && obj.Parent() == obj.Pkg().Scope()
				for _, value := range p.assigned[obj] {
					from := p.flowOf(value.pkg, value.expr, depth-1)
					if shared {
						from = from.withoutParams()
					}
					take(from)
				}
			}
			return false
		case *ast.SelectorExpr:
			if selection := pkg.info.Selections[e]; selection != nil && selection.Kind() == types.FieldVal {
				if field := selection.Obj().(*types.Var); depth > 0 && textual(field.Type()) {
					for _, value := range p.fields[field.Origin()] {
						take(p.flowOf(value.pkg, value.expr, depth-1).inField())
					}
				}
				return false
			}
		case *ast.CallExpr:
			decl := p.staticDecl(pkg, e)
			if decl == nil {
				return true
			}
			if depth > 0 && textual(pkg.info.Types[e].Type) {
				returned := p.returnFlow(decl)
				f.fragments = append(f.fragments, returned.fragments...)
				for ref, routes := range returned.params {
					if ref.owner == decl && ref.index < len(e.Args) {
						from := p.flowOf(pkg, e.Args[ref.index], depth-1)
						if routes&whole == 0 {
							from = from.asPart()
						}
						take(from)
					}
				}
			}
			return false
		}
		return true
	})
	slices.Sort(f.fragments)
	f.fragments = slices.Compact(f.fragments)
	p.flows[key] = f
	return f
}

func (p *Program) returnFlow(decl *ast.FuncDecl) flow {
	if returned, ok := p.returns[decl]; ok {
		if returned == nil {
			return flow{}
		}
		return *returned
	}
	p.returns[decl] = nil
	var f flow
	pkg := p.owners[decl]
	ast.Inspect(decl.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			for _, result := range node.Results {
				if textual(pkg.info.Types[result].Type) {
					f.merge(p.flowOf(pkg, result, flowDepth-1))
				}
			}
		}
		return true
	})
	p.returns[decl] = &f
	return f
}

func calledName(call *ast.CallExpr) string {
	if id := calledIdent(call.Fun); id != nil {
		return id.Name
	}
	return ""
}

// sinks holds each function that takes a statement and the positions of those parameters, each with
// whether the parameter can be the whole statement or only a part of one.
func (p *Program) sinks(statements Statements) map[ast.Node]map[int]bool {
	sinks := map[ast.Node]map[int]bool{}
	var queue []callSite
	for node, pkg := range p.owners {
		ast.Inspect(bodyOf(node), func(x ast.Node) bool {
			if _, ok := x.(*ast.FuncLit); ok && x != node {
				return false
			}
			if call, ok := x.(*ast.CallExpr); ok {
				if _, ok := statements.Slots[calledName(call)]; ok {
					queue = append(queue, callSite{pkg, call})
				}
			}
			return true
		})
	}
	for len(queue) > 0 {
		site := queue[0]
		queue = queue[1:]
		for position, isWhole := range p.slots(site.pkg, site.call, statements, sinks) {
			for ref, routes := range p.statementFlow(site.pkg, site.call.Args[position], isWhole).params {
				canBeWhole := routes&(whole|stored) != 0
				if known, ok := sinks[ref.owner][ref.index]; ok && (known || !canBeWhole) {
					continue
				}
				if sinks[ref.owner] == nil {
					sinks[ref.owner] = map[int]bool{}
				}
				sinks[ref.owner][ref.index] = canBeWhole
				if decl, ok := ref.owner.(*ast.FuncDecl); ok {
					queue = append(queue, p.callers[decl]...)
				}
			}
		}
	}
	return sinks
}

func (p *Program) statementFlow(pkg *programPackage, arg ast.Expr, isWhole bool) flow {
	f := p.flowOf(pkg, arg, flowDepth)
	if !isWhole {
		f = f.asPart()
	}
	return f
}

func (p *Program) slots(pkg *programPackage, call *ast.CallExpr, statements Statements, sinks map[ast.Node]map[int]bool) map[int]bool {
	positions := map[int]bool{}
	if decl := p.staticDecl(pkg, call); decl != nil {
		for position, isWhole := range sinks[decl] {
			if position < len(call.Args) {
				positions[position] = isWhole
			}
		}
	} else if position, ok := statements.Slots[calledName(call)]; ok && position < len(call.Args) {
		positions[position] = true
	}
	maps.DeleteFunc(positions, func(position int, _ bool) bool { return !textual(pkg.info.Types[call.Args[position]].Type) })
	return positions
}

func (p *Program) effect(pkg *programPackage, call *ast.CallExpr, statements Statements, sinks map[ast.Node]map[int]bool) bool {
	if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && slices.Contains(statements.Always, selector.Sel.Name) {
		return true
	}
	for position, isWhole := range p.slots(pkg, call, statements, sinks) {
		arg := call.Args[position]
		if value := pkg.info.Types[arg].Value; value != nil && value.Kind() == constant.String {
			if statements.Judge(constant.StringVal(value)) {
				return true
			}
			continue
		}
		f := p.statementFlow(pkg, arg, isWhole)
		switch {
		case len(f.fragments) > 0:
			if statements.Judge(strings.Join(f.fragments, " _ ")) {
				return true
			}
		case len(f.params) == 0:
			return true
		}
	}
	return false
}
