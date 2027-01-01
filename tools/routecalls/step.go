package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"net/http"
	"slices"
)

func (r *reader) exec(list []ast.Stmt, s *state) ([]*state, error) {
	states := []*state{s}
	for _, stmt := range list {
		var next []*state
		for _, s := range states {
			if s.ended {
				next = append(next, s)
				continue
			}
			after, err := r.step(stmt, s)
			if err != nil {
				return nil, err
			}
			next = append(next, after...)
		}
		states = next
	}
	return states, nil
}

func (r *reader) step(stmt ast.Stmt, s *state) ([]*state, error) {
	info := s.frame.pkg.TypesInfo
	same := []*state{s}
	skip := func() ([]*state, error) {
		if r.sends(stmt, info) {
			return nil, fault("it sends from a statement that the tool does not follow")
		}
		s.partial = true
		r.forget(stmt, s)
		return same, nil
	}
	switch stmt := stmt.(type) {
	case *ast.ExprStmt:
		if call, ok := stmt.X.(*ast.CallExpr); ok && testMethod(info, call) == "Helper" {
			return same, nil
		}
		held, err := r.eval(stmt.X, s)
		if err != nil {
			return nil, err
		}
		if held.expr != nil {
			return skip()
		}
		return same, nil
	case *ast.DeclStmt:
		for _, spec := range stmt.Decl.(*ast.GenDecl).Specs {
			if spec, ok := spec.(*ast.ValueSpec); !ok || len(spec.Values) > 0 {
				return skip()
			}
		}
		return same, nil
	case *ast.AssignStmt:
		if len(stmt.Lhs) != 1 || len(stmt.Rhs) != 1 || stmt.Tok != token.DEFINE && stmt.Tok != token.ASSIGN {
			return skip()
		}
		held, err := r.eval(stmt.Rhs[0], s)
		if err != nil {
			return nil, err
		}
		switch target := ast.Unparen(stmt.Lhs[0]).(type) {
		case *ast.Ident:
			s.bind(info.ObjectOf(target), held)
			return same, nil
		case *ast.IndexExpr:
			name, ok := ast.Unparen(target.X).(*ast.Ident)
			key := info.Types[target.Index].Value
			if !ok || key == nil || key.Kind() != constant.String {
				return skip()
			}
			object := info.ObjectOf(name)
			if old := s.frame.lookup(object); old != nil && (old.expr != nil || old.hole != nil) {
				grown := *old
				grown.added = append(slices.Clone(old.added), entry{constant.StringVal(key), held})
				s.bind(object, &grown)
				return same, nil
			}
		}
		return skip()
	case *ast.ReturnStmt:
		s.ended = true
		switch len(stmt.Results) {
		case 0:
		case 1:
			held, err := r.eval(stmt.Results[0], s)
			if err != nil {
				return nil, err
			}
			s.result = held
		default:
			if r.sends(stmt, info) {
				return nil, fault("it gives more than one result")
			}
			s.partial, s.result = true, &value{}
		}
		return same, nil
	case *ast.IfStmt:
		if stmt.Init == nil && stmt.Else == nil {
			if held, status := r.statusCheck(stmt.Cond, s); held != nil && status != 0 {
				if !stops(info, stmt.Body) {
					return nil, fault("it goes on after another status")
				}
				held.answer.request.required = status
				return same, nil
			}
		}
		chosen := r.choice(stmt.Cond, s)
		if chosen == nil || stmt.Init != nil {
			if stmt.Else != nil || !fails(info, stmt.Body) {
				if r.sends(stmt, info) || returns(stmt) {
					return nil, fault("it chooses by something that the tool does not follow")
				}
			}
			return skip()
		}
		var ends []*state
		for _, same := range []bool{true, false} {
			if chosen.hole == nil && same != chosen.same {
				continue
			}
			branch := *s
			branch.frame = &frame{pkg: s.frame.pkg, vars: maps.Clone(s.frame.vars), outer: s.frame.outer, types: s.frame.types, depth: s.frame.depth}
			branch.requests = slices.Clone(s.requests)
			if chosen.hole != nil {
				branch.conditions = append(slices.Clone(s.conditions), condition{chosen.hole, chosen.value, same == chosen.same})
			}
			var list []ast.Stmt
			if same {
				list = stmt.Body.List
			} else if stmt.Else != nil {
				list = []ast.Stmt{stmt.Else}
			}
			after, err := r.exec(list, &branch)
			if err != nil {
				return nil, err
			}
			ends = append(ends, after...)
		}
		return ends, nil
	case *ast.BlockStmt:
		return r.exec(stmt.List, s)
	}
	return skip()
}

func (r *reader) forget(stmt ast.Stmt, s *state) {
	ast.Inspect(stmt, func(n ast.Node) bool {
		if set, ok := n.(*ast.AssignStmt); ok {
			for _, target := range set.Lhs {
				if name := rootOf(target); name != nil {
					if object := s.frame.pkg.TypesInfo.ObjectOf(name); object != nil {
						s.bind(object, &value{})
					}
				}
			}
		}
		return true
	})
}

func rootOf(expr ast.Expr) *ast.Ident {
	for {
		switch e := ast.Unparen(expr).(type) {
		case *ast.Ident:
			return e
		case *ast.SelectorExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.StarExpr:
			expr = e.X
		default:
			return nil
		}
	}
}

func (r *reader) choice(expr ast.Expr, s *state) *condition {
	compared, ok := ast.Unparen(expr).(*ast.BinaryExpr)
	if !ok || compared.Op != token.EQL && compared.Op != token.NEQ {
		return nil
	}
	at := &value{frame: s.frame}
	left, right := r.term(at.beside(compared.X)), r.term(at.beside(compared.Y))
	if right.op != "constant" {
		left, right = right, left
	}
	switch {
	case right.op != "constant":
		return nil
	case left.op == "hole":
		return &condition{left.hole, right.name, compared.Op == token.EQL}
	case left.op == "constant":
		return &condition{same: (left.name == right.name) == (compared.Op == token.EQL)}
	}
	return nil
}

func (r *reader) statusCheck(expr ast.Expr, s *state) (*value, int) {
	compared, ok := ast.Unparen(expr).(*ast.BinaryExpr)
	if !ok || compared.Op != token.NEQ {
		return nil, 0
	}
	code, wanted := ast.Unparen(compared.X), compared.Y
	if _, ok := r.constant(code, s); ok {
		code, wanted = ast.Unparen(wanted), code
	}
	status, known := r.constant(wanted, s)
	divided := false
	if quotient, ok := code.(*ast.BinaryExpr); ok && quotient.Op == token.QUO {
		by, _ := r.constant(quotient.Y, s)
		if by != 100 {
			return nil, 0
		}
		code, divided = ast.Unparen(quotient.X), true
	}
	chosen, ok := code.(*ast.SelectorExpr)
	if !ok || chosen.Sel.Name != "Code" {
		return nil, 0
	}
	held, err := r.eval(chosen.X, s)
	if err != nil || held.answer == nil || held.answer.decoded != nil || !known {
		return nil, 0
	}
	if divided && status != anySuccess {
		return nil, 0
	}
	return held, int(status)
}

func (r *reader) constant(expr ast.Expr, s *state) (int64, bool) {
	t := r.term((&value{frame: s.frame}).beside(expr))
	if t.op != "constant" {
		return 0, false
	}
	return constant.Int64Val(constant.MakeFromLiteral(t.name, token.INT, 0))
}

func testMethod(info *types.Info, call *ast.CallExpr) string {
	if callee := calleeOf(info, call); callee != nil && callee.Pkg() != nil && callee.Pkg().Path() == "testing" {
		return callee.Name()
	}
	return ""
}

func asksElsewhere(t types.Type) bool {
	return isHandler(t) || slices.Contains([]string{"*testing.T", "*testing.B", "testing.TB", "context.Context"}, types.TypeString(t, nil))
}

func stops(info *types.Info, body *ast.BlockStmt) bool {
	if len(body.List) != 1 {
		return false
	}
	stmt, ok := body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := stmt.X.(*ast.CallExpr)
	return ok && slices.Contains([]string{"Fatal", "Fatalf", "FailNow"}, testMethod(info, call))
}

func fails(info *types.Info, body ast.Node) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			found = found || slices.Contains([]string{"Fatal", "Fatalf", "FailNow", "Error", "Errorf", "Fail"}, testMethod(info, call))
		}
		return !found
	})
	return found
}

func returns(n ast.Node) bool {
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.ReturnStmt, *ast.BranchStmt:
			found = true
		case *ast.FuncLit:
			return false
		}
		return !found
	})
	return found
}

func success(status int) bool {
	return status == anySuccess || status >= http.StatusOK && status < http.StatusMultipleChoices
}

type helper struct {
	name string
	f    *function
	ways []*state
}

func (r *reader) readHelper(name string, f *function) (*helper, error) {
	h := &helper{name: name, f: f}
	inner := &frame{pkg: f.pkg, vars: map[types.Object]*value{}, depth: 1}
	for _, field := range f.decl.Type.Params.List {
		for _, parameter := range field.Names {
			object, ok := f.pkg.TypesInfo.Defs[parameter].(*types.Var)
			if ok {
				inner.vars[object] = &value{hole: object}
			}
		}
	}
	ends, err := r.exec(f.decl.Body.List, &state{frame: inner})
	if err != nil {
		return nil, fmt.Errorf("read the helper %s: %w", name, err)
	}
	for _, end := range ends {
		if len(end.requests) == 1 {
			h.ways = append(h.ways, end)
		}
	}
	if len(h.ways) == 0 {
		return nil, fmt.Errorf("read the helper %s: it sends no single request", name)
	}
	return h, nil
}
