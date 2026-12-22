package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
)

// readLayerUses reads each use of table and of a row's field in the non-test files: the table is
// read only where readLayerLoop's loops define a row from it (defined) or measured by len, and a
// row's field only called, so that what those loops run is the table's literal; each other use is a
// fault. It takes each function of package api a file names but to call it or as a row's wrap
// (wraps): one whose calls the census cannot list (passesLayer).
func (r *reader) readLayerUses(files []*ast.File, table *types.Var, defined, wraps map[*ast.Ident]bool) {
	info := r.pass.TypesInfo
	fields := map[types.Object]string{}
	if slice, ok := table.Type().Underlying().(*types.Slice); ok {
		if structure, ok := slice.Elem().Underlying().(*types.Struct); ok {
			for field := range structure.Fields() {
				if slices.Contains(layerFields, field.Name()) {
					fields[field] = field.Name()
				}
			}
		}
	}
	for _, file := range files {
		called, measured := map[*ast.Ident]bool{}, map[*ast.Ident]bool{}
		ast.Inspect(file, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.CallExpr:
				fun := ast.Unparen(x.Fun)
				switch generic := fun.(type) {
				case *ast.IndexExpr:
					fun = ast.Unparen(generic.X)
				case *ast.IndexListExpr:
					fun = ast.Unparen(generic.X)
				}
				if ident := namingIdent(fun); ident != nil {
					called[ident] = true
				}
				if builtin, ok := info.Uses[namingIdent(fun)].(*types.Builtin); ok && builtin.Name() == "len" && len(x.Args) == 1 {
					if operand, ok := ast.Unparen(x.Args[0]).(*ast.Ident); ok {
						measured[operand] = true
					}
				}
			case *ast.SelectorExpr:
				if selection, ok := info.Selections[x]; ok && selection.Kind() == types.FieldVal && fields[selection.Obj()] != "" && !called[x.Sel] {
					r.layerFault(x.Pos(), layerTableName, "a row's "+fields[selection.Obj()]+" is read here but to call it, so the census cannot tell where its functions run: call a row's fields in place")
				}
			case *ast.Ident:
				switch object := info.Uses[x].(type) {
				case *types.Var:
					if object == table && !defined[x] && !measured[x] {
						r.layerFault(x.Pos(), layerTableName, "routeLayerTable is used here, outside the loops of routeLayers and judgeStep, so the census cannot hold what those loops run to its literal: read the table only in those loops")
					}
				case *types.Func:
					if object.Pkg() == r.pass.Pkg && !called[x] && !wraps[x] {
						r.layerTable.taken[object.Origin()] = true
					}
				}
			}
			return true
		})
	}
}

// readNextLayers reads each call package api makes of its own function's next-layer parameter
// (nextLayer) as no call: the census walks the route's handler from the route table, and each layer
// from routeLayerTable's rows. Where a function assigns a parameter each of its callers passes the
// next layer in (passesLayer), each function the summary stores there stays a callee of the call,
// and a value the census cannot name (namesLayer) makes the call a fault.
func (r *reader) readNextLayers() {
	for _, n := range r.all {
		if !n.api {
			continue
		}
		for _, c := range n.calls {
			ident, ok := ast.Unparen(c.expr.Fun).(*ast.Ident)
			if !ok {
				continue
			}
			param, _ := r.pass.TypesInfo.Uses[ident].(*types.Var)
			owner := r.layerTable.owners[param]
			if owner == nil || !handlerFunc(param.Type()) {
				continue
			}
			if r.nextLayer(param) {
				c.callees = nil
				r.layerTable.calls[c] = layerCall{runs: nextLayerCall, in: n}
				continue
			}
			writes := r.varWrites(owner, param)
			if len(writes) == 0 || !r.passesLayer(owner, param) {
				continue
			}
			for _, write := range writes {
				if !r.namesLayer(owner, write.value) {
					r.layerFault(c.expr.Pos(), owner.name, "it calls "+param.Name()+", the parameter each of its callers passes the next layer in, which it assigns at "+r.place(write.at)+
						" a value the census cannot name, so the census cannot tell what the call runs: call the next layer it is passed, or assign it a declared function")
					break
				}
			}
		}
	}
}

// nextLayer reports whether param is a next-layer parameter: an http.HandlerFunc parameter of a
// declared function of package api that the function never assigns, and that each call of the
// function passes the next layer in (passesLayer). A parameter met again while it is read is none,
// so functions that pass each other's parameters in a cycle pass no next layer.
func (r *reader) nextLayer(param *types.Var) bool {
	if state := r.layerTable.next[param]; state != layerUnread {
		return state == layerNext
	}
	r.layerTable.next[param] = layerReading
	owner := r.layerTable.owners[param]
	next := owner != nil && handlerFunc(param.Type()) && len(r.varWrites(owner, param)) == 0 && r.passesLayer(owner, param)
	r.layerTable.next[param] = layerNotNext
	if next {
		r.layerTable.next[param] = layerNext
	}
	return next
}

// passesLayer reports whether each call of fn passes in its parameter param routeLayers' loop
// handler, or the caller's own next-layer parameter. fn's calls are listed only where no package
// but api names fn and api's non-test files name it but to call it only as a row's wrap: then each
// call is one the program lists (callersOf), or routeLayers' loop's call of a row's wrap.
func (r *reader) passesLayer(fn *node, param *types.Var) bool {
	index := slices.Index(fn.params, param)
	if index < 0 || fn.object == nil || fn.exported() || r.layerTable.taken[fn.object] {
		return false
	}
	callers := slices.Clone(r.callersOf(fn))
	var loops []caller
	for c, settled := range r.layerTable.calls {
		if settled.runs == "wrap" && slices.Contains(c.callees, fn) && !slices.ContainsFunc(callers, func(held caller) bool { return held.call == c }) {
			loops = append(loops, caller{fn: settled.in, call: c})
		}
	}
	slices.SortFunc(loops, func(x, y caller) int { return int(x.call.expr.Pos() - y.call.expr.Pos()) })
	callers = append(callers, loops...)
	if len(callers) == 0 {
		return false
	}
	for _, each := range callers {
		if !each.fn.api || each.call.expr == nil {
			return false
		}
		argument, ok := ast.Unparen(r.layerArgument(fn, each.call, index)).(*ast.Ident)
		if !ok {
			return false
		}
		passed, _ := r.pass.TypesInfo.Uses[argument].(*types.Var)
		owner := r.layerTable.owners[passed]
		switch {
		case passed != nil && passed == r.layerTable.handlers[each.call]:
		case owner != nil && (owner == each.fn || each.fn.declaring == owner) && r.nextLayer(passed):
		default:
			return false
		}
	}
	return true
}

// layerArgument is the argument of c, a call that runs fn, that fn's parameter index takes: c's
// argument index, or the one after it where c passes fn's receiver first, as a call through a func
// value or of a method expression does; nil where a variadic tail passes it.
func (r *reader) layerArgument(fn *node, c *call, index int) ast.Expr {
	if fn.object.Signature().Recv() != nil && r.passesReceiver(fn, c) {
		index++
	}
	if index >= len(c.expr.Args) || c.expr.Ellipsis.IsValid() && index == len(c.expr.Args)-1 {
		return nil
	}
	return c.expr.Args[index]
}

// passesReceiver reports whether c passes fn's receiver as its first argument.
func (r *reader) passesReceiver(fn *node, c *call) bool {
	if r.calledFunc(c.expr) != nil {
		selector, ok := ast.Unparen(c.expr.Fun).(*ast.SelectorExpr)
		if !ok {
			return false
		}
		selection, ok := r.pass.TypesInfo.Selections[selector]
		return ok && selection.Kind() == types.MethodExpr
	}
	t := r.pass.TypesInfo.TypeOf(c.expr.Fun)
	if t == nil {
		return false
	}
	signature, ok := t.Underlying().(*types.Signature)
	return ok && signature.Params().Len() == fn.object.Signature().Params().Len()+1
}

// varWrite is a place that writes a variable, and the value it assigns: nil where the place assigns
// no one value of its own (a step by ++ or --, the taking of its address, a range's, one of
// several results, a declaration with no value). defines marks the variable's declaration, and
// addressed the taking of its address, through which a callee can write it.
type varWrite struct {
	at        token.Pos
	value     ast.Expr
	defines   bool
	addressed bool
}

// varWrites is each place fn's body, its literals' among them, writes variable, a parameter or a
// local of fn: an assignment, a step, a range into it, a declaration, or the taking of its address.
func (r *reader) varWrites(fn *node, variable *types.Var) []varWrite {
	info := r.pass.TypesInfo
	names := func(expression ast.Expr) bool {
		ident, ok := ast.Unparen(expression).(*ast.Ident)
		return ok && info.ObjectOf(ident) == variable
	}
	var writes []varWrite
	ast.Inspect(fn.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.AssignStmt:
			for index, target := range x.Lhs {
				if !names(target) {
					continue
				}
				write := varWrite{at: x.Pos(), defines: info.Defs[ast.Unparen(target).(*ast.Ident)] == variable}
				if len(x.Lhs) == len(x.Rhs) && (x.Tok == token.ASSIGN || x.Tok == token.DEFINE) {
					write.value = x.Rhs[index]
				}
				writes = append(writes, write)
			}
		case *ast.ValueSpec:
			for index, name := range x.Names {
				if info.Defs[name] != variable {
					continue
				}
				write := varWrite{at: name.Pos(), defines: true}
				if len(x.Names) == len(x.Values) {
					write.value = x.Values[index]
				}
				writes = append(writes, write)
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND && names(x.X) {
				writes = append(writes, varWrite{at: x.Pos(), addressed: true})
			}
		case *ast.IncDecStmt:
			if names(x.X) {
				writes = append(writes, varWrite{at: x.Pos()})
			}
		case *ast.RangeStmt:
			if x.Key != nil && names(x.Key) || x.Value != nil && names(x.Value) {
				writes = append(writes, varWrite{at: x.Pos(), defines: x.Tok == token.DEFINE})
			}
		}
		return true
	})
	return writes
}

// assigned reports whether fn writes variable other than by its declaration or by taking its
// address.
func (r *reader) assigned(fn *node, variable *types.Var) bool {
	return slices.ContainsFunc(r.varWrites(fn, variable), func(write varWrite) bool { return !write.defines && !write.addressed })
}

// namesLayer reports whether value, a value fn assigns a parameter each of its callers passes the
// next layer in, is one the census can name, as the summary names a store (storeFunc): nil, a
// function named in place, or another next-layer parameter of fn.
func (r *reader) namesLayer(fn *node, value ast.Expr) bool {
	if value == nil {
		return false
	}
	if ident, ok := ast.Unparen(value).(*ast.Ident); ok {
		switch object := r.pass.TypesInfo.Uses[ident].(type) {
		case *types.Nil:
			return true
		case *types.Var:
			if r.layerTable.owners[object] == fn && r.nextLayer(object) {
				return true
			}
		}
	}
	return r.functionValue(value) != nil
}

// handlerFunc reports whether t is net/http's HandlerFunc.
func handlerFunc(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	return ok && objectKey(named.Obj()) == "net/http.HandlerFunc"
}
