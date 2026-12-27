//go:build !race

package api

import (
	"go/ast"
	"go/types"
)

func (p *rawSourceProof) factory(expr ast.Expr) (resource string, proved bool) {
	if expr == nil {
		return "", false
	}
	expr = ast.Unparen(expr)
	p.last = expr
	before := len(p.failures)
	defer func() {
		if !proved && len(p.failures) == before {
			p.refuse("unread factory supplier", expr)
		}
	}()
	if _, indexed := expr.(*ast.IndexExpr); indexed {
		return p.refuse("element factory source is not proved", expr)
	}
	if !p.enter(expr) {
		return "", false
	}
	defer delete(p.active, expr)
	typ := p.s.info.TypeOf(expr)
	if guardType(typ) == guardStore+".LeasePool" {
		method, _, _ := types.LookupFieldOrMethod(typ, false, nil, "Acquire")
		f, ok := method.(*types.Func)
		return "loop leases", ok && p.s.reservedLeaseSource(f)
	}
	if rawAuditType(typ) {
		delete(p.active, expr)
		return p.expression(expr)
	}
	if typ != nil && !types.IsInterface(typ) {
		method, _, _ := types.LookupFieldOrMethod(typ, false, nil, "Acquire")
		f, ok := method.(*types.Func)
		if !ok {
			return "", false
		}
		field, ok := p.s.factoryBackingField(f)
		if !ok {
			return "", false
		}
		return p.factoryValues(field)
	}
	if call, ok := expr.(*ast.CallExpr); ok {
		if p.s.info.Types[call.Fun].IsType() && len(call.Args) == 1 {
			return p.factory(call.Args[0])
		}
		var supplied string
		allProved := true
		bodies := p.s.direct(call)
		if len(bodies) == 0 {
			return "", false
		}
		for _, body := range bodies {
			if len(p.s.allReturns[body]) == 0 {
				p.refuse("unread factory return in "+body.name, call)
				allProved = false
				continue
			}
			for _, ret := range p.s.allReturns[body] {
				if len(ret.Results) == 0 {
					p.refuse("bare factory return in "+body.name, call)
					allProved = false
					continue
				}
				if p.s.info.Types[ret.Results[0]].IsNil() {
					continue
				}
				next, proved := p.factory(ret.Results[0])
				if !p.merge(&supplied, next, proved) {
					allProved = false
				}
			}
		}
		if !allProved || supplied == "" {
			return "", false
		}
		return supplied, true
	}
	return p.factoryValues(p.s.variable(expr))
}

func (p *rawSourceProof) factoryValues(v *types.Var) (string, bool) {
	if v == nil || p.s.takeOpaque[v] || !p.enter(v) {
		return "", false
	}
	defer delete(p.active, v)
	var resource string
	ok := true
	if v.Kind() == types.ParamVar {
		initial, proved := p.factoryParameter(v)
		if !p.merge(&resource, initial, proved) {
			ok = false
		}
	}
	for _, value := range p.s.values[v] {
		if p.s.info.Types[value].IsNil() {
			continue
		}
		next, proved := p.factory(value)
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
	if v.Kind() == types.ParamVar {
		if !ok || resource == "" {
			return "", false
		}
		return resource, true
	}
	for _, incoming := range p.s.incoming[v] {
		var next string
		var proved bool
		if incoming.result != nil {
			next, proved = p.result(incoming.result.call, incoming.result.index)
		} else if !p.s.info.Types[incoming.value].IsNil() {
			next, proved = p.factory(incoming.value)
		} else {
			continue
		}
		if !p.merge(&resource, next, proved) {
			ok = false
		}
	}
	if !ok || resource == "" {
		return "", false
	}
	return resource, true
}

func (s *writeGuardGraph) factoryBackingField(f *types.Func) (*types.Var, bool) {
	body := s.declared[f.Origin()]
	if body == nil || body.sig.Recv() == nil || body.body == nil || len(s.allReturns[body]) == 0 {
		return nil, false
	}
	var acquire *ast.CallExpr
	var field *types.Var
	for _, call := range s.calls[body] {
		method := s.called(call.Fun)
		if method == nil || method.Name() != "Acquire" {
			continue
		}
		selector, ok := s.callReceiver(call).(*ast.SelectorExpr)
		if !ok || s.variable(selector.X) != body.sig.Recv() || acquire != nil {
			return nil, false
		}
		field = s.variable(selector)
		if field == nil || !field.IsField() {
			return nil, false
		}
		acquire = call
	}
	if acquire == nil {
		return nil, false
	}
	for _, ret := range s.allReturns[body] {
		if len(ret.Results) == 1 && ast.Unparen(ret.Results[0]) == acquire {
			continue
		}
		if len(ret.Results) != 2 {
			return nil, false
		}
		conn := s.variable(ret.Results[0])
		if !s.onlyRawResult(conn, acquire, 0) {
			return nil, false
		}
	}
	return field, true
}
