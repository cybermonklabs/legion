package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
)

func (s *Sink) objectVar(expression ast.Expr) *types.Var {
	switch e := ast.Unparen(expression).(type) {
	case *ast.Ident:
		variable, _ := s.info.Uses[e].(*types.Var)
		return variable
	case *ast.SelectorExpr:
		variable, _ := s.info.Uses[e.Sel].(*types.Var)
		return variable
	}
	return nil
}

func (s *Sink) variable(variable *types.Var, at token.Pos, as valueKind, seen map[*types.Var]bool) []Origin {
	unread := []Origin{{Kind: ReadUnread}}
	switch {
	case packageLevel(variable) && as == readsFunc:
		return []Origin{{Kind: ReadStored, Var: variable}}
	case packageLevel(variable) && as == readsError:
		return []Origin{{Kind: ReadVar, Name: objectName(variable)}}
	case packageLevel(variable) && as == readsCode && variable.Pkg().Path() == CodePackage:
		return []Origin{{Kind: ReadCode, Name: objectName(variable)}}
	case packageLevel(variable):
		return unread
	case slices.Contains(s.params, variable):
		param := []Origin{{Kind: ReadParam, Value: slices.Index(s.params, variable)}}
		if held := s.assignmentsOf(variable); held.unread || len(held.values) > 0 {
			if held.unread {
				return unread
			}
			return append(param, s.local(variable, at, as, seen)...)
		}
		return param
	case slices.Contains(s.results, variable):
		return append(s.zero(as), s.local(variable, at, as, seen)...)
	case as == readsFunc && variable == s.recv:
		if held := s.assignmentsOf(variable); held.unread || len(held.values) > 0 {
			return unread
		}
		return []Origin{{Kind: ReadParam, Value: -1}}
	case variable.Pos() < s.body.Pos() || variable.Pos() >= s.body.End():
		if as == readsFunc || as == readsError {
			return []Origin{{Kind: ReadCapture, Var: variable}}
		}
		return unread
	}
	return s.local(variable, at, as, seen)
}

func (*Sink) zero(as valueKind) []Origin {
	if as == readsStatus {
		return []Origin{{Kind: ReadConstant}}
	}
	return []Origin{{Kind: ReadNil}}
}

func (s *Sink) local(variable *types.Var, at token.Pos, as valueKind, seen map[*types.Var]bool) []Origin {
	if seen[variable] {
		return nil
	}
	seen[variable] = true
	held := s.assignmentsOf(variable)
	if held.unread || (len(held.values) == 0 && !slices.Contains(s.results, variable) && !slices.Contains(s.params, variable)) {
		return []Origin{{Kind: ReadUnread}}
	}
	var origins []Origin
	for _, each := range held.values {
		switch {
		case each.zero:
			origins = append(origins, s.zero(as)...)
		case each.variadic > 0 && s.unassigned(each.variadic-1):
			origins = append(origins, Origin{Kind: ReadVariadic, Value: each.variadic - 1})
		case each.variadic > 0:
			origins = append(origins, Origin{Kind: ReadUnread, Name: "element of an assigned variadic parameter"})
		case each.call != nil && s.reaches(each.call.End(), at):
			origins = append(origins, s.result(each.call, each.result, as, seen))
		case each.value != nil && s.reaches(each.value.End(), at):
			origins = append(origins, s.values(each.value, as, seen)...)
		case each.element != nil && as == readsFunc:
			origins = append(origins, s.elements(each.element, seen)...)
		case each.element != nil:
			origins = append(origins, Origin{Kind: ReadUnread})
		}
	}
	return origins
}

func (s *Sink) reaches(end, at token.Pos) bool {
	if end <= at {
		return true
	}
	if s.loops == nil {
		s.loops = []ast.Node{}
		ast.Inspect(s.body, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ForStmt, *ast.RangeStmt:
				s.loops = append(s.loops, x)
			case *ast.BranchStmt:
				s.jumps = s.jumps || x.Tok == token.GOTO
			}
			return true
		})
	}
	return s.jumps || slices.ContainsFunc(s.loops, func(loop ast.Node) bool { return loop.Pos() <= at && end <= loop.End() })
}

func (s *Sink) variadicParam(expression ast.Expr) int {
	ident, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok || !s.variadic {
		return -1
	}
	if variable, ok := s.info.Uses[ident].(*types.Var); !ok || len(s.params) == 0 || s.params[len(s.params)-1] != variable {
		return -1
	}
	return len(s.params) - 1
}

func (s *Sink) unassigned(index int) bool {
	held := s.assignmentsOf(s.params[index])
	return !held.unread && len(held.values) == 0
}

// VariadicParam is the index of the variadic parameter expression names, which the body never
// assigns; -1 for any other expression.
func (s *Sink) VariadicParam(expression ast.Expr) int {
	if index := s.variadicParam(expression); index >= 0 && s.unassigned(index) {
		return index
	}
	return -1
}

// SpreadElements is each element of a slice that expression, spread into a variadic call, holds
// where it is a slice literal or a local the body assigns once from one; ok is false for any other
// slice.
func (s *Sink) SpreadElements(expression ast.Expr) ([]ast.Expr, bool) {
	if elements, ok := s.literalElements(expression); ok {
		return elements, true
	}
	if variable := s.localOf(expression); variable != nil {
		if held := s.assignmentsOf(variable); !held.unread && len(held.values) == 1 && held.values[0].value != nil {
			return s.literalElements(held.values[0].value)
		}
	}
	return nil, false
}

func (s *Sink) assignmentsOf(variable *types.Var) *assignments {
	if s.locals == nil {
		s.readLocals()
	}
	if held := s.locals[variable]; held != nil {
		return held
	}
	return &assignments{}
}

func (s *Sink) readLocals() {
	s.locals = map[*types.Var]*assignments{}
	held := func(expression ast.Expr) *assignments {
		ident, ok := ast.Unparen(expression).(*ast.Ident)
		if !ok {
			return nil
		}
		variable, _ := s.info.ObjectOf(ident).(*types.Var)
		if variable == nil || packageLevel(variable) {
			return nil
		}
		if s.locals[variable] == nil {
			s.locals[variable] = &assignments{}
		}
		return s.locals[variable]
	}
	tuple := func(each *assignments, values []ast.Expr, index int, target ast.Expr) {
		if c, ok := ast.Unparen(values[0]).(*ast.CallExpr); ok && len(values) == 1 {
			each.values = append(each.values, assigned{call: c, result: index})
			return
		}
		if element, ok := ast.Unparen(values[0]).(*ast.IndexExpr); ok && len(values) == 1 && index == 0 {
			if _, isFunc := s.info.TypeOf(target).Underlying().(*types.Signature); isFunc {
				each.values = append(each.values, assigned{value: element})
				return
			}
		}
		if assertion, ok := ast.Unparen(values[0]).(*ast.TypeAssertExpr); ok && len(values) == 1 && index == 0 {
			if c, ok := ast.Unparen(assertion.X).(*ast.CallExpr); ok && contextLoad(s.info, c) != "" {
				each.values = append(each.values, assigned{value: assertion})
				return
			}
		}
		each.unread = true
	}
	asTargets := map[*ast.UnaryExpr]bool{}
	var visit func(root ast.Node, lit *ast.FuncLit)
	visit = func(root ast.Node, lit *ast.FuncLit) {
		ast.Inspect(root, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				visit(x.Body, x)
				return false
			case *ast.AssignStmt:
				for index, target := range x.Lhs {
					if element, ok := ast.Unparen(target).(*ast.IndexExpr); ok {
						if s.info.TypeOf(element.X) != nil && funcElement(s.info.TypeOf(element.X)) != nil {
							if each := held(element.X); each != nil {
								each.unread = true
							}
						}
						if variable := collectionAlias(s.info, element.X); variable != nil && !packageLevel(variable) && nestedTextCollection(variable.Type()) {
							if s.locals[variable] == nil {
								s.locals[variable] = &assignments{}
							}
							s.locals[variable].unread = true
						}
					}
					each := held(target)
					switch {
					case each == nil:
					case x.Tok != token.ASSIGN && x.Tok != token.DEFINE:
						each.unread = true
					case len(x.Lhs) == len(x.Rhs):
						each.values = append(each.values, assigned{value: x.Rhs[index]})
					default:
						tuple(each, x.Rhs, index, target)
					}
				}
			case *ast.ValueSpec:
				for index, name := range x.Names {
					each := held(name)
					switch {
					case each == nil:
					case len(x.Values) == 0:
						each.values = append(each.values, assigned{zero: true})
					case len(x.Values) == len(x.Names):
						each.values = append(each.values, assigned{value: x.Values[index]})
					default:
						tuple(each, x.Values, index, name)
					}
				}
			case *ast.RangeStmt:
				if x.Tok == token.ASSIGN {
					for _, target := range []ast.Expr{x.Key, x.Value} {
						if target == nil {
							continue
						}
						if _, direct := ast.Unparen(target).(*ast.Ident); direct {
							continue
						}
						if variable := collectionAlias(s.info, target); variable != nil && !packageLevel(variable) && collectionStorage(variable.Type()) {
							if s.locals[variable] == nil {
								s.locals[variable] = &assignments{}
							}
							s.locals[variable].unread = true
						}
					}
				}
				if each := held(x.Key); each != nil {
					each.unread = true
				}
				if each := held(x.Value); each != nil {
					elements, ok := s.literalElements(x.X)
					variadic := s.variadicParam(x.X)
					_, isFunc := s.info.TypeOf(x.Value).Underlying().(*types.Signature)
					switch {
					case lit == nil && !ok && variadic < 0 && isFunc && x.Tok == token.DEFINE:
						each.values = append(each.values, assigned{element: x.X})
					case lit != nil || !ok && variadic < 0:
						each.unread = true
					case variadic >= 0:
						each.values = append(each.values, assigned{variadic: variadic + 1})
					}
					for _, element := range elements {
						each.values = append(each.values, assigned{value: element})
					}
				}
			case *ast.IncDecStmt:
				if each := held(x.X); each != nil {
					each.unread = true
				}
			case *ast.CallExpr:
				if fn := calledFunc(s.info, x); fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "errors" && fn.Name() == "As" && len(x.Args) == 2 {
					if target, ok := ast.Unparen(x.Args[1]).(*ast.UnaryExpr); ok && target.Op == token.AND {
						if each := held(target.X); each != nil {
							asTargets[target] = true
							each.values = append(each.values, assigned{value: x.Args[0]})
						}
					}
				}
				if _, value, ok := atomicStore(s.info, x); ok && value != nil {
					for _, argument := range x.Args {
						if address, ok := ast.Unparen(argument).(*ast.UnaryExpr); ok && address.Op == token.AND && address.X == value {
							asTargets[address] = true
						}
					}
				}
			case *ast.UnaryExpr:
				if x.Op == token.AND && !asTargets[x] {
					if each := held(x.X); each != nil {
						each.unread = true
					}
				}
			}
			return true
		})
	}
	visit(s.body, nil)
}
