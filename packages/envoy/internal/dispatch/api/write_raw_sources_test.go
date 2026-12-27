//go:build !race

package api

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"sync/atomic"
)

type rawSourceEndpoint struct {
	function, callee, resource, reason string
}

var rawSourceEndpoints = []rawSourceEndpoint{
	{guardDispatch + "processes.Register", guardPGX + "/pgxpool.NewWithConfig", "process registry", "Register opens its own pool with the store's registry budget and retains it until Deregister closes it."},
	{guardDispatch + "hnswfreeze.Worker.Pass", guardPGX + ".ConnectConfig", "HNSW freeze", "The pass opens and closes its work connection under the store's HNSW freeze connection budget."},
}

const rawSourceStepLimit = 4096

type rawSourceCounters struct {
	max atomic.Int64
}

func (s *writeGuardGraph) observeSourceSteps(steps int) {
	if s.sourceChecks == nil {
		return
	}
	for {
		previous := s.sourceChecks.max.Load()
		if previous >= int64(steps) || s.sourceChecks.max.CompareAndSwap(previous, int64(steps)) {
			return
		}
	}
}

type rawSourceProof struct {
	s        *writeGuardGraph
	active   map[any]bool
	left     int
	failures []string
	last     ast.Expr
}

func (s *writeGuardGraph) rawSource(expr ast.Expr) (string, bool) {
	resource, proved, _ := s.rawSourceDetails(expr)
	return resource, proved
}

func (s *writeGuardGraph) rawSourceDetails(expr ast.Expr) (string, bool, string) {
	proof := rawSourceProof{s: s, active: map[any]bool{}, left: rawSourceStepLimit}
	resource, proved := proof.expression(expr)
	s.observeSourceSteps(rawSourceStepLimit - proof.left)
	if proved && len(proof.failures) == 0 {
		return resource, true, ""
	}
	cause := strings.Join(proof.failures, "; ")
	if cause == "" {
		cause = "unread supplier"
		if proof.last != nil {
			cause += " at " + types.ExprString(proof.last)
		}
	}
	return resource, false, fmt.Sprintf("%s (steps=%d, limit=%d)", cause, rawSourceStepLimit-proof.left, rawSourceStepLimit)
}

func (p *rawSourceProof) refuse(cause string, expr ast.Expr) (string, bool) {
	if expr != nil {
		cause += " at " + types.ExprString(expr)
	}
	if !slices.Contains(p.failures, cause) {
		p.failures = append(p.failures, cause)
	}
	return "", false
}

func (p *rawSourceProof) merge(current *string, next string, proved bool) bool {
	if !proved || next == "" {
		return false
	}
	if *current != "" && *current != next {
		p.refuse("mixed resources "+*current+" and "+next, p.last)
		return false
	}
	*current = next
	return true
}

func (p *rawSourceProof) enter(key any) bool {
	if p.left == 0 {
		p.refuse("source proof limit exhausted", p.last)
		return false
	}
	if p.active[key] {
		p.refuse("cyclic supplier", p.last)
		return false
	}
	p.left--
	p.active[key] = true
	return true
}

func (p *rawSourceProof) expression(expr ast.Expr) (resource string, proved bool) {
	if expr == nil {
		return "", false
	}
	expr = ast.Unparen(expr)
	p.last = expr
	before := len(p.failures)
	defer func() {
		if !proved && len(p.failures) == before {
			p.refuse("unread supplier", expr)
		}
	}()
	if _, indexed := expr.(*ast.IndexExpr); indexed {
		return p.refuse("element source is not proved", expr)
	}
	if !p.enter(expr) {
		return "", false
	}
	defer delete(p.active, expr)
	if call, ok := expr.(*ast.CallExpr); ok {
		return p.result(call, 0)
	}
	v := p.s.variable(expr)
	if v == nil {
		return p.refuse("unresolved supplier", expr)
	}
	if p.s.takeOpaque[v] {
		return p.refuse("opaque assignment to "+v.Name(), expr)
	}
	if source, recognized, proved := p.s.rawCallbackSource(v); recognized {
		if !proved {
			return "", false
		}
		return p.expression(source)
	}
	if !p.enter(v) {
		return "", false
	}
	defer delete(p.active, v)
	if v.Kind() == types.ParamVar && !p.s.judgedAtCallers[v] {
		return p.refuse("parameter has an unread caller", expr)
	}
	ok := true
	for _, value := range p.s.values[v] {
		if p.s.info.Types[value].IsNil() {
			continue
		}
		next, proved := p.expression(value)
		if !p.merge(&resource, next, proved) {
			ok = false
		}
	}
	for _, result := range p.s.results[v] {
		next, proved := p.result(result.call, result.index)
		if !p.merge(&resource, next, proved) {
			ok = false
		}
	}
	for _, incoming := range p.s.incoming[v] {
		if incoming.result != nil {
			next, proved := p.result(incoming.result.call, incoming.result.index)
			if !p.merge(&resource, next, proved) {
				ok = false
			}
		} else if !p.s.info.Types[incoming.value].IsNil() {
			next, proved := p.expression(incoming.value)
			if !p.merge(&resource, next, proved) {
				ok = false
			}
		}
	}
	if !ok || resource == "" {
		return "", false
	}
	return resource, true
}

func (p *rawSourceProof) result(call *ast.CallExpr, index int) (string, bool) {
	key := guardResult{call, index}
	p.last = call
	if !p.enter(key) {
		return "", false
	}
	defer delete(p.active, key)
	f := p.s.called(call.Fun)
	if f == nil {
		return "", false
	}
	if index == 0 {
		if guardMethod(f, guardStore+".Pool", "Compaction") && p.s.compactionSource(f) {
			return "document compaction", true
		}
		if guardMethod(f, guardStore+".LeasePool", "Acquire") && p.s.reservedLeaseSource(f) {
			return "loop leases", true
		}
		if guardMethod(f, guardStore+".LeaseCallers", "ForAll") && p.s.reservedLeaseGroup(f) {
			return "loop leases", true
		}
		if resource, ok := p.s.rawAcquisitionEndpoint(call, f); ok {
			return resource, true
		}
		if f.Name() == "Acquire" && f.Signature().Recv() != nil && types.IsInterface(f.Signature().Recv().Type()) {
			return p.factory(p.s.callReceiver(call))
		}
		switch guardReceiver(f) {
		case guardPGX + "/pgxpool.Pool", guardPGX + "/pgxpool.Conn", guardPGX + ".Conn", guardPGX + "/pgxpool.Tx":
			switch f.Name() {
			case "Acquire", "Conn", "PgConn", "Begin", "BeginTx":
				return p.expression(p.s.callReceiver(call))
			}
		}
	}
	bodies := p.s.direct(call)
	if len(bodies) == 0 {
		return "", false
	}
	var resource string
	ok := true
	for _, body := range bodies {
		if body.sig == nil || index >= body.sig.Results().Len() || len(p.s.allReturns[body]) == 0 {
			p.refuse("unread return in "+body.name, call)
			ok = false
			continue
		}
		for _, ret := range p.s.allReturns[body] {
			if len(ret.Results) == 0 {
				p.refuse("bare return in "+body.name, call)
				ok = false
				continue
			}
			if len(ret.Results) == 1 {
				if inner, isCall := ast.Unparen(ret.Results[0]).(*ast.CallExpr); isCall {
					if _, tuple := p.s.info.TypeOf(inner).(*types.Tuple); tuple {
						next, proved := p.result(inner, index)
						if !p.merge(&resource, next, proved) {
							ok = false
						}
						continue
					}
				}
			}
			if index >= len(ret.Results) {
				p.refuse("missing return value in "+body.name, call)
				ok = false
				continue
			}
			value := ret.Results[index]
			if p.s.info.Types[value].IsNil() {
				continue
			}
			next, proved := p.expression(value)
			if !p.merge(&resource, next, proved) {
				ok = false
			}
		}
	}
	if !ok || resource == "" {
		return "", false
	}
	return resource, true
}

func rawFunctionSite(f *types.Func) string {
	if f == nil || f.Pkg() == nil {
		return ""
	}
	if recv := guardReceiver(f); recv != "" {
		return recv + "." + f.Name()
	}
	return f.Pkg().Path() + "." + f.Name()
}

func (s *writeGuardGraph) rawAcquisitionEndpoint(call *ast.CallExpr, f *types.Func) (string, bool) {
	owner := s.enclosingAt(call.Pos())
	if owner == nil || owner.object == nil {
		return "", false
	}
	for _, endpoint := range rawSourceEndpoints {
		if endpoint.function != rawFunctionSite(owner.object) || endpoint.callee != rawFunctionSite(f) || strings.TrimSpace(endpoint.reason) == "" {
			continue
		}
		switch endpoint.resource {
		case "process registry":
			if len(call.Args) == 2 && s.registryPoolConfig(call, call.Args[1]) {
				return endpoint.resource, true
			}
		case "HNSW freeze":
			if len(call.Args) == 2 && s.freezeTransportConfig(owner, call) {
				return endpoint.resource, true
			}
		}
	}
	return "", false
}

func (s *writeGuardGraph) registryPoolConfig(call *ast.CallExpr, expr ast.Expr) bool {
	v := s.variable(expr)
	if v == nil || v.Kind() != types.LocalVar || len(s.values[v]) != 1 || len(s.results[v]) != 0 || len(s.incoming[v]) != 0 || s.takeOpaque[v] {
		return false
	}
	config, ok := ast.Unparen(s.values[v][0]).(*ast.CallExpr)
	if !ok || !guardMethod(s.called(config.Fun), guardStore+".Pool", "Config") {
		return false
	}
	owner := s.enclosingAt(call.Pos())
	var max, min, idle int
	valid := true
	ast.Inspect(owner.body, func(n ast.Node) bool {
		if assignment, ok := n.(*ast.AssignStmt); ok {
			for i, left := range assignment.Lhs {
				field, ok := ast.Unparen(left).(*ast.SelectorExpr)
				if !ok || s.variable(field.X) != v {
					continue
				}
				if len(assignment.Lhs) != len(assignment.Rhs) {
					valid = false
					continue
				}
				right := assignment.Rhs[i]
				switch field.Sel.Name {
				case "MaxConns":
					max++
					set, ok := right.(*ast.CallExpr)
					valid = valid && ok && guardPackage(s.called(set.Fun)) == guardStore && s.called(set.Fun).Name() == "RegistryPoolSize" && len(set.Args) == 0
				case "MinConns":
					min++
					valid = valid && types.ExprString(right) == "0"
				case "MinIdleConns":
					idle++
					valid = valid && types.ExprString(right) == "0"
				default:
					valid = false
				}
			}
		}
		return true
	})
	return valid && max == 1 && min == 1 && idle == 1
}

func (s *writeGuardGraph) freezeTransportConfig(owner *lockFunction, call *ast.CallExpr) bool {
	v := s.variable(call.Args[1])
	if v == nil || len(s.values[v]) != 1 || len(s.results[v]) != 0 || len(s.incoming[v]) != 0 {
		return false
	}
	config, ok := ast.Unparen(s.values[v][0]).(*ast.SelectorExpr)
	if !ok || config.Sel.Name != "ConnConfig" {
		return false
	}
	base, ok := ast.Unparen(config.X).(*ast.CallExpr)
	if !ok || !guardMethod(s.called(base.Fun), guardStore+".Pool", "Config") {
		return false
	}
	var acquisitions int
	closed := false
	var conn *types.Var
	ast.Inspect(owner.body, func(n ast.Node) bool {
		if n == nil {
			return true
		}
		if v := s.guardIsAssign(n, call); v != nil {
			conn = v
		}
		if sent, ok := n.(*ast.CallExpr); ok && guardPackage(s.called(sent.Fun)) == guardPGX && s.called(sent.Fun).Name() == "ConnectConfig" {
			acquisitions++
		}
		return true
	})
	if conn == nil {
		return false
	}
	ast.Inspect(owner.body, func(n ast.Node) bool {
		if sent, ok := n.(*ast.CallExpr); ok && guardMethod(s.called(sent.Fun), guardPGX+".Conn", "Close") && s.variable(s.callReceiver(sent)) == conn {
			closed = true
		}
		return true
	})
	return acquisitions == 1 && closed
}

func (s *writeGuardGraph) compactionSource(f *types.Func) bool {
	body := s.declared[f.Origin()]
	if body == nil || len(body.body.List) != 1 {
		return false
	}
	ret, ok := body.body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}
	call, ok := ret.Results[0].(*ast.CallExpr)
	if !ok || !guardMethod(s.called(call.Fun), guardStore+".Pool", "separate") || len(call.Args) != 5 || s.variable(s.callReceiver(call)) != body.sig.Recv() {
		return false
	}
	address, ok := ast.Unparen(call.Args[0]).(*ast.UnaryExpr)
	if !ok || address.Op != token.AND {
		return false
	}
	field, ok := ast.Unparen(address.X).(*ast.SelectorExpr)
	if !ok || field.Sel.Name != "compaction" || s.variable(field.X) != body.sig.Recv() {
		return false
	}
	size, ok := ast.Unparen(call.Args[1]).(*ast.SelectorExpr)
	if !ok || size.Sel.Name != "Compaction" {
		return false
	}
	sizes, ok := ast.Unparen(size.X).(*ast.SelectorExpr)
	name, named := s.text(call.Args[2])
	app, application := s.text(call.Args[3])
	return ok && sizes.Sel.Name == "sizes" && s.variable(sizes.X) == body.sig.Recv() &&
		named && name == "document compaction" && application && app == "dispatch-compaction" && s.info.Types[call.Args[4]].IsNil()
}

func (s *writeGuardGraph) reservedLeaseSource(f *types.Func) bool {
	body := s.declared[f.Origin()]
	if body == nil || body.body == nil || len(body.body.List) != 1 || !s.reservedLeaseConstruction() {
		return false
	}
	ret, ok := body.body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}
	call, ok := ret.Results[0].(*ast.CallExpr)
	if !ok || !guardMethod(s.called(call.Fun), guardPGX+"/pgxpool.Pool", "Acquire") {
		return false
	}
	field, ok := s.callReceiver(call).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	variable := s.variable(field)
	return variable != nil && variable.IsField() && variable.Pkg() != nil && variable.Pkg().Path() == guardStore &&
		variable.Name() == "pool" && !variable.Exported() && guardType(s.info.TypeOf(field.X)) == guardStore+".LeasePool"
}

func (s *writeGuardGraph) rawCallbackSource(v *types.Var) (ast.Expr, bool, bool) {
	for literal, body := range s.literals {
		if body.sig == nil || body.sig.Params().Len() != 1 || body.sig.Params().At(0) != v {
			continue
		}
		for _, parent := range s.functions {
			for _, call := range s.calls[parent] {
				if !guardMethod(s.called(call.Fun), guardDispatch+"docs.PgVersioned", "lockRoom") || len(call.Args) != 5 || ast.Unparen(call.Args[4]) != literal {
					continue
				}
				if len(s.values[v]) != 0 || len(s.results[v]) != 0 || len(s.incoming[v]) != 0 {
					return nil, true, false
				}
				return call.Args[3], true, s.roomCallbackContract(s.called(call.Fun))
			}
		}
	}
	return nil, false, false
}

func (s *writeGuardGraph) onlyRawResult(v *types.Var, call *ast.CallExpr, index int) bool {
	return v != nil && !s.takeOpaque[v] && len(s.values[v]) == 0 && len(s.incoming[v]) == 0 && len(s.results[v]) == 1 && s.results[v][0] == (guardResult{call, index})
}

func (s *writeGuardGraph) roomCallbackContract(f *types.Func) bool {
	body := s.declared[f.Origin()]
	if body == nil || body.sig.Params().Len() != 5 {
		return false
	}
	source, callback := body.sig.Params().At(3), body.sig.Params().At(4)
	var held *ast.CallExpr
	var supplied *ast.FuncLit
	var conn *types.Var
	for _, call := range s.calls[body] {
		if guardMethod(s.called(call.Fun), guardDispatch+"docs.PgVersioned", "holdRoom") && len(call.Args) == 4 {
			if held != nil {
				return false
			}
			held = call
			supplied, _ = ast.Unparen(call.Args[3]).(*ast.FuncLit)
		}
	}
	if held == nil || supplied == nil {
		return false
	}
	ast.Inspect(body.body, func(n ast.Node) bool {
		if n != nil {
			if v := s.guardIsAssign(n, held); v != nil {
				conn = v
			}
		}
		return true
	})
	if !s.onlyRawResult(conn, held, 0) {
		return false
	}
	invocations := 0
	for _, call := range s.calls[body] {
		if s.variable(call.Fun) == callback {
			if len(call.Args) != 1 || s.variable(call.Args[0]) != conn {
				return false
			}
			invocations++
		}
	}
	inner := s.literals[supplied]
	if inner == nil {
		return false
	}
	var acquired *ast.CallExpr
	var innerConn *types.Var
	for _, call := range s.calls[inner] {
		if s.variable(s.callReceiver(call)) == source && s.called(call.Fun) != nil && s.called(call.Fun).Name() == "Acquire" {
			if acquired != nil {
				return false
			}
			acquired = call
		}
	}
	if acquired == nil {
		return false
	}
	ast.Inspect(inner.body, func(n ast.Node) bool {
		if n != nil {
			if v := s.guardIsAssign(n, acquired); v != nil {
				innerConn = v
			}
		}
		return true
	})
	if !s.onlyRawResult(innerConn, acquired, 0) {
		return false
	}
	for _, ret := range s.allReturns[inner] {
		if len(ret.Results) != 2 || !s.info.Types[ret.Results[0]].IsNil() && s.variable(ret.Results[0]) != innerConn {
			return false
		}
	}
	return invocations == 1 && len(s.allReturns[inner]) > 0 && s.holdRoomReturnsAcquired(s.called(held.Fun))
}

func (s *writeGuardGraph) holdRoomReturnsAcquired(f *types.Func) bool {
	body := s.declared[f.Origin()]
	if body == nil || body.sig.Params().Len() != 4 {
		return false
	}
	var acquired *ast.CallExpr
	var conn *types.Var
	for _, call := range s.calls[body] {
		if s.variable(call.Fun) == body.sig.Params().At(3) {
			if acquired != nil {
				return false
			}
			acquired = call
		}
	}
	if acquired == nil {
		return false
	}
	ast.Inspect(body.body, func(n ast.Node) bool {
		if n != nil {
			if v := s.guardIsAssign(n, acquired); v != nil {
				conn = v
			}
		}
		return true
	})
	if !s.onlyRawResult(conn, acquired, 0) {
		return false
	}
	for _, ret := range s.allReturns[body] {
		if len(ret.Results) != 4 || !s.info.Types[ret.Results[0]].IsNil() && s.variable(ret.Results[0]) != conn {
			return false
		}
	}
	return len(s.allReturns[body]) > 0
}
