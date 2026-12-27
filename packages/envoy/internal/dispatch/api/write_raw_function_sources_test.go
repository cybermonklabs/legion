//go:build !race

package api

import (
	"go/ast"
	"go/types"
	"slices"
)

func sourceReference(expr ast.Expr) *ast.Ident {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return expr
	case *ast.SelectorExpr:
		return expr.Sel
	}
	return nil
}

func (s *writeGuardGraph) indexSourceFunctionUses() {
	s.sourceUses = map[types.Object][]*ast.Ident{}
	s.sourceInvocations = map[*ast.Ident]*ast.CallExpr{}
	s.sourcePasses = map[*ast.Ident][]*types.Var{}
	for id, object := range s.info.Uses {
		if s.testPackages[s.packageAt(id.Pos())] {
			continue
		}
		if _, function := object.(*types.Func); !function {
			variable, ok := object.(*types.Var)
			if !ok || !s.functionTyped(variable.Type()) {
				continue
			}
		}
		if f, ok := object.(*types.Func); ok {
			object = f.Origin()
			if f.Signature().Recv() != nil && types.IsInterface(f.Signature().Recv().Type()) {
				for _, body := range s.funcTargets(f) {
					if body.object != nil {
						s.sourceUses[body.object.Origin()] = append(s.sourceUses[body.object.Origin()], id)
					}
				}
			}
		}
		s.sourceUses[object] = append(s.sourceUses[object], id)
	}
	for fn, calls := range s.calls {
		if s.testPackages[fn.path] {
			continue
		}
		for _, call := range calls {
			if id := sourceReference(call.Fun); id != nil {
				s.sourceInvocations[id] = call
			}
		}
	}
	for parameter, incoming := range s.incoming {
		owner := s.enclosingAt(parameter.Pos())
		if parameter.Kind() != types.ParamVar || owner == nil || owner.body == nil || !s.functionTyped(parameter.Type()) {
			continue
		}
		for _, arg := range incoming {
			if arg.value == nil || len(s.direct(arg.expr)) == 0 {
				continue
			}
			if id := sourceReference(arg.value); id != nil {
				s.sourcePasses[id] = append(s.sourcePasses[id], parameter.Origin())
			}
		}
	}
}

func (p *rawSourceProof) functionCalls(fn *lockFunction) ([]*ast.CallExpr, bool) {
	if fn == nil || fn.object == nil {
		return nil, false
	}
	objects := []types.Object{fn.object.Origin()}
	seen := map[types.Object]bool{}
	var calls []*ast.CallExpr
	ok := true
	for len(objects) > 0 {
		object := objects[0]
		objects = objects[1:]
		if seen[object] {
			continue
		}
		if !p.enter(object) {
			return nil, false
		}
		delete(p.active, object)
		seen[object] = true
		for _, id := range p.s.sourceUses[object] {
			p.last = id
			if call := p.s.sourceInvocations[id]; call != nil {
				if !slices.Contains(calls, call) {
					calls = append(calls, call)
				}
				continue
			}
			parameters := p.s.sourcePasses[id]
			if len(parameters) == 0 {
				p.refuse("function escapes calls and parameter pass-ons", id)
				ok = false
				continue
			}
			for _, parameter := range parameters {
				objects = append(objects, parameter)
			}
		}
	}
	return calls, ok && len(calls) > 0
}

func (p *rawSourceProof) factoryParameter(v *types.Var) (string, bool) {
	owner := p.s.enclosingAt(v.Pos())
	if owner == nil || owner.object == nil {
		return p.refuse("factory parameter has no readable owner", p.last)
	}
	before := len(p.failures)
	calls, complete := p.functionCalls(owner)
	if !complete && len(p.failures) == before {
		p.refuse("factory parameter has unread calls in "+owner.name, p.last)
	}
	index := -1
	for i, parameter := range slices.Collect(owner.sig.Params().Variables()) {
		if parameter == v {
			index = i
			break
		}
	}
	if index < 0 {
		return p.refuse("factory parameter index is unresolved in "+owner.name, p.last)
	}
	var resource string
	ok := complete
	for _, call := range calls {
		argument := index + p.s.argumentOffset(call)
		if argument >= len(call.Args) {
			p.refuse("factory argument is not explicit in "+owner.name, call)
			ok = false
			continue
		}
		next, proved := p.factory(call.Args[argument])
		if !p.merge(&resource, next, proved) {
			ok = false
		}
	}
	if !ok || resource == "" {
		return "", false
	}
	return resource, true
}
