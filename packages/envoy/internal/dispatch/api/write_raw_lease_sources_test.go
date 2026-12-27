//go:build !race

package api

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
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
	return guardMethod(method, guardStore+".LeaseCallers", "For") && s.reservesOneName(method)
}

func (s *writeGuardGraph) receiverField(expr ast.Expr, receiver *types.Var) *types.Var {
	field, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok || s.plainVariable(field.X) != receiver {
		return nil
	}
	if v := s.variable(field); v != nil && v.IsField() && v.Pkg() != nil && v.Pkg().Path() == guardStore {
		return v
	}
	return nil
}

func (s *writeGuardGraph) returnsLeasePool(stmt ast.Stmt, receiver *types.Var, slot func(ast.Expr) ast.Expr) bool {
	ret, ok := stmt.(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 2 || !s.info.Types[ret.Results[1]].IsNil() {
		return false
	}
	lease := s.receiverField(slot(ast.Unparen(ret.Results[0])), receiver)
	return lease != nil && lease.Name() == "pool" && guardType(lease.Type()) == guardStore+".LeasePool"
}

func (s *writeGuardGraph) returnsOwnLeasePool(stmt ast.Stmt, receiver *types.Var) bool {
	return s.returnsLeasePool(stmt, receiver, func(result ast.Expr) ast.Expr {
		pool, ok := result.(*ast.SelectorExpr)
		if !ok {
			return nil
		}
		field := s.variable(pool)
		if field == nil || !field.IsField() || field.Name() != "pool" || field.Pkg() == nil || field.Pkg().Path() != guardStore {
			return nil
		}
		return pool.X
	})
}

func (s *writeGuardGraph) reservesOneName(method *types.Func) bool {
	reservation := s.declared[method.Origin()]
	if reservation == nil || reservation.sig.Recv() == nil || reservation.sig.Params().Len() != 1 || reservation.body == nil || len(reservation.body.List) != 5 {
		return false
	}
	receiver, name, steps := reservation.sig.Recv(), reservation.sig.Params().At(0), reservation.body.List
	guards := func(call *ast.CallExpr, name string) *types.Var {
		if call == nil || !guardMethod(s.called(call.Fun), "sync.Mutex", name) {
			return nil
		}
		return s.receiverField(s.callReceiver(call), receiver)
	}
	locked, ok := steps[0].(*ast.ExprStmt)
	unlocked, second := steps[1].(*ast.DeferStmt)
	if !ok || !second {
		return false
	}
	lock, _ := ast.Unparen(locked.X).(*ast.CallExpr)
	if mutex := guards(lock, "Lock"); mutex == nil || mutex != guards(unlocked.Call, "Unlock") {
		return false
	}
	taken, ok := steps[2].(*ast.IfStmt)
	if !ok || taken.Init != nil || taken.Else != nil || !s.refuses(taken.Body, 2, nil) {
		return false
	}
	names := func(expr ast.Expr) *types.Var {
		call, ok := ast.Unparen(expr).(*ast.CallExpr)
		if !ok || len(call.Args) != 2 || call.Ellipsis.IsValid() || s.plainVariable(call.Args[1]) != name {
			return nil
		}
		return s.receiverField(call.Args[0], receiver)
	}
	held, ok := ast.Unparen(taken.Cond).(*ast.CallExpr)
	kept, second := steps[3].(*ast.AssignStmt)
	if !ok || !second || rawFunctionSite(s.called(held.Fun)) != "slices.Contains" || kept.Tok != token.ASSIGN || len(kept.Lhs) != 1 || len(kept.Rhs) != 1 {
		return false
	}
	added, ok := ast.Unparen(kept.Rhs[0]).(*ast.CallExpr)
	if !ok || s.object(added.Fun) != types.Universe.Lookup("append") {
		return false
	}
	if reserved := names(held); reserved == nil || reserved != names(added) || reserved != s.receiverField(kept.Lhs[0], receiver) {
		return false
	}
	return s.returnsLeasePool(steps[4], receiver, func(result ast.Expr) ast.Expr {
		address, ok := result.(*ast.UnaryExpr)
		if !ok || address.Op != token.AND {
			return nil
		}
		return address.X
	})
}

func (s *writeGuardGraph) assignments(path string, v *types.Var) (found []*ast.AssignStmt) {
	for _, source := range s.sources {
		if source.importPath != path || s.testPackages[source.importPath] {
			continue
		}
		ast.Inspect(source.file, func(n ast.Node) bool {
			if assign, ok := n.(*ast.AssignStmt); ok && slices.ContainsFunc(assign.Lhs, func(left ast.Expr) bool { return s.variable(left) == v }) {
				found = append(found, assign)
			}
			return true
		})
	}
	return found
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
	if opened == nil || len(s.assignments(guardStore, opened)) != 1 || len(s.incoming[opened]) != 0 || s.takeOpaque[opened] {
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
				s.variable(pair.Value) != opened || len(s.assignments(guardStore, field)) != 0 || len(s.assignments(guardStore, registryField)) != 0 || s.takeOpaque[field] {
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
