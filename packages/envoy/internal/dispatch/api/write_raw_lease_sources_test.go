//go:build !race

package api

import (
	"go/ast"
	"go/token"
	"go/types"
)

func (s *writeGuardGraph) reservedLeaseGroup(f *types.Func) bool {
	group := s.declared[f.Origin()]
	if group == nil || group.body == nil || group.sig.Recv() == nil || group.sig.Params().Len() != 1 || !group.sig.Variadic() ||
		len(group.body.List) != 3 || !s.reservedLeaseConstruction() {
		return false
	}
	receiver, names := group.sig.Recv(), group.sig.Params().At(0)
	return s.refusesNoNames(group.body.List[0], names) &&
		s.reservesEachLeaseName(group.body.List[1], receiver, names) &&
		s.returnsOwnLeasePool(group.body.List[2], receiver)
}

func (s *writeGuardGraph) refusesNoNames(stmt ast.Stmt, names *types.Var) bool {
	branch, ok := stmt.(*ast.IfStmt)
	if !ok || branch.Init != nil || branch.Else != nil || !s.refuses(branch.Body, 2, nil) {
		return false
	}
	count := func(expr ast.Expr) bool {
		call, ok := ast.Unparen(expr).(*ast.CallExpr)
		return ok && len(call.Args) == 1 && s.object(call.Fun) == types.Universe.Lookup("len") && s.plainVariable(call.Args[0]) == names
	}
	zero := func(expr ast.Expr) bool {
		value := s.info.Types[expr].Value
		return value != nil && value.ExactString() == "0"
	}
	cond, ok := ast.Unparen(branch.Cond).(*ast.BinaryExpr)
	return ok && cond.Op == token.EQL && (count(cond.X) && zero(cond.Y) || zero(cond.X) && count(cond.Y))
}

func (s *writeGuardGraph) reservesEachLeaseName(stmt ast.Stmt, receiver, names *types.Var) bool {
	loop, ok := stmt.(*ast.RangeStmt)
	if !ok || loop.Tok != token.DEFINE || s.plainVariable(loop.X) != names || len(loop.Body.List) != 1 {
		return false
	}
	name, call := s.plainVariable(loop.Value), s.checkedCall(loop.Body.List[0], 2)
	if name == nil || call == nil || len(call.Args) != 1 || s.plainVariable(call.Args[0]) != name || s.plainVariable(s.callReceiver(call)) != receiver {
		return false
	}
	method := s.called(call.Fun)
	return guardMethod(method, guardStore+".LeaseCallers", "For") && s.leaseReservationReturnsOwnPool(method)
}

func (s *writeGuardGraph) returnsOwnLeasePool(stmt ast.Stmt, receiver *types.Var) bool {
	ret, ok := stmt.(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 2 || !s.info.Types[ret.Results[1]].IsNil() {
		return false
	}
	pool, ok := ast.Unparen(ret.Results[0]).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	lease, ok := ast.Unparen(pool.X).(*ast.SelectorExpr)
	field := s.variable(pool)
	return ok && s.plainVariable(lease.X) == receiver && guardType(s.info.TypeOf(lease)) == guardStore+".LeasePool" &&
		field != nil && field.IsField() && field.Name() == "pool" && field.Pkg() != nil && field.Pkg().Path() == guardStore
}

func (s *writeGuardGraph) leaseReservationReturnsOwnPool(method *types.Func) bool {
	reservation := s.declared[method.Origin()]
	if reservation == nil || reservation.sig.Recv() == nil || reservation.body == nil || len(reservation.body.List) == 0 {
		return false
	}
	ret, ok := reservation.body.List[len(reservation.body.List)-1].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 2 || !s.info.Types[ret.Results[1]].IsNil() {
		return false
	}
	address, ok := ast.Unparen(ret.Results[0]).(*ast.UnaryExpr)
	if !ok || address.Op != token.AND {
		return false
	}
	field, ok := ast.Unparen(address.X).(*ast.SelectorExpr)
	return ok && s.variable(field.X) == reservation.sig.Recv() && guardType(s.info.TypeOf(field)) == guardStore+".LeasePool"
}

func (s *writeGuardGraph) reservedLeaseConstruction() bool {
	body := s.named["store.Pool.Leases"]
	if body == nil || body.sig == nil || body.sig.Recv() == nil || body.body == nil {
		return false
	}
	receiver := body.sig.Recv()
	ownField := func(expr ast.Expr, name string) bool {
		field, ok := ast.Unparen(expr).(*ast.SelectorExpr)
		if !ok || s.variable(field.X) != receiver {
			return false
		}
		object := s.variable(field)
		return object != nil && object.IsField() && object.Pkg() != nil &&
			object.Pkg().Path() == guardStore && object.Name() == name
	}
	var acquisition *ast.CallExpr
	for _, call := range s.calls[body] {
		if !guardMethod(s.called(call.Fun), guardStore+".Pool", "openSeparateLocked") {
			continue
		}
		if acquisition != nil || len(call.Args) != 5 || s.variable(s.callReceiver(call)) != receiver {
			return false
		}
		address, ok := ast.Unparen(call.Args[0]).(*ast.UnaryExpr)
		if !ok || address.Op != token.AND || !ownField(address.X, "leases") {
			return false
		}
		size, ok := ast.Unparen(call.Args[1]).(*ast.SelectorExpr)
		if !ok || size.Sel.Name != "Leases" || !ownField(size.X, "sizes") {
			return false
		}
		name, named := s.text(call.Args[2])
		app, application := s.text(call.Args[3])
		if !named || name != "loop leases" || !application || app != "" || !s.info.Types[call.Args[4]].IsNil() {
			return false
		}
		acquisition = call
	}
	if acquisition == nil {
		return false
	}
	var opened *types.Var
	ast.Inspect(body.body, func(n ast.Node) bool {
		if n != nil {
			if v := s.guardIsAssign(n, acquisition); v != nil {
				opened = v
			}
		}
		return true
	})
	if opened == nil || len(s.values[opened]) != 0 || len(s.incoming[opened]) != 0 || s.takeOpaque[opened] {
		return false
	}
	initialized, valid := false, true
	ast.Inspect(body.body, func(n ast.Node) bool {
		assignment, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for index, left := range assignment.Lhs {
			if !ownField(left, "leaseCallers") {
				continue
			}
			if initialized || len(assignment.Lhs) != len(assignment.Rhs) {
				valid = false
				continue
			}
			address, ok := ast.Unparen(assignment.Rhs[index]).(*ast.UnaryExpr)
			if !ok || address.Op != token.AND {
				valid = false
				continue
			}
			registry, ok := ast.Unparen(address.X).(*ast.CompositeLit)
			if !ok || guardType(s.info.TypeOf(registry)) != guardStore+".LeaseCallers" || len(registry.Elts) != 1 {
				valid = false
				continue
			}
			entry, ok := registry.Elts[0].(*ast.KeyValueExpr)
			if !ok {
				valid = false
				continue
			}
			registryField := s.variable(entry.Key)
			lease, ok := ast.Unparen(entry.Value).(*ast.CompositeLit)
			if !ok || registryField == nil || !registryField.IsField() || registryField.Name() != "pool" ||
				guardType(registryField.Type()) != guardStore+".LeasePool" || guardType(s.info.TypeOf(lease)) != guardStore+".LeasePool" || len(lease.Elts) != 1 {
				valid = false
				continue
			}
			pair, ok := lease.Elts[0].(*ast.KeyValueExpr)
			if !ok {
				valid = false
				continue
			}
			field := s.variable(pair.Key)
			if field == nil || !field.IsField() || field.Name() != "pool" || field.Pkg() == nil || field.Pkg().Path() != guardStore ||
				s.variable(pair.Value) != opened || len(s.results[field]) != 0 || len(s.incoming[field]) != 0 || s.takeOpaque[field] {
				valid = false
				continue
			}
			for _, value := range s.values[field] {
				if s.variable(value) != opened {
					valid = false
				}
			}
			for _, value := range s.values[registryField] {
				if ast.Unparen(value) != lease {
					valid = false
				}
			}
			for _, value := range s.values[s.variable(left)] {
				if !s.info.Types[value].IsNil() && ast.Unparen(value) != address {
					valid = false
				}
			}
			initialized = true
		}
		return true
	})
	if !valid || !initialized {
		return false
	}
	var returned bool
	for _, ret := range s.allReturns[body] {
		if len(ret.Results) != 2 {
			return false
		}
		if s.info.Types[ret.Results[0]].IsNil() {
			continue
		}
		if !ownField(ret.Results[0], "leaseCallers") || !s.info.Types[ret.Results[1]].IsNil() {
			return false
		}
		returned = true
	}
	return returned
}
