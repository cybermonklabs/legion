package contractsource

import (
	"go/token"

	"golang.org/x/tools/go/ssa"
)

func (proof *externalInputProof) contained() bool {
	seen := map[externalInputKey]bool{}
	for index := 0; index < len(proof.aliases); index++ {
		value, path := proof.aliases[index].value, proof.aliases[index].path
		if len(path) == 0 {
			continue
		}
		key := externalKey(value, path)
		if seen[key] {
			continue
		}
		seen[key] = true
		if literal, ok := value.(*ssa.Const); ok {
			if literal.Value != nil {
				return false
			}
			continue
		}
		if len(path) > externalPathLimit || !proof.step() || !proof.aliasOrigins(value, path) {
			return false
		}
		for _, use := range *value.Referrers() {
			if !proof.step() || !proof.aliasUse(value, path, use) {
				return false
			}
		}
	}
	return true
}

func (proof *externalInputProof) aliasOrigins(value ssa.Value, path []externalProjection) bool {
	if parent, rest, ok := externalParent(value, path); ok {
		proof.reach(parent, rest)
		return true
	}
	switch value.(type) {
	case *ssa.Alloc, *ssa.MakeSlice:
		return true
	case *ssa.Call, *ssa.Extract, *ssa.Parameter, *ssa.FreeVar, *ssa.Phi, *ssa.ChangeType:
	default:
		return false
	}
	sources, known := externalAppend(value)
	if !known {
		sources, known = proof.analyzer.flow.sources(value)
	}
	for _, source := range sources {
		if !proof.project(source, path).known {
			return false
		}
		proof.reach(source, path)
	}
	return known && len(sources) != 0
}

func (proof *externalInputProof) aliasUse(value ssa.Value, path []externalProjection, use ssa.Instruction) bool {
	deref := externalProjection{kind: externalDeref}
	switch use := use.(type) {
	case *ssa.DebugRef, *ssa.BinOp:
		return true
	case *ssa.Phi:
		proof.reach(use, path)
		return true
	case *ssa.ChangeType:
		proof.reach(use, path)
		return true
	case *ssa.Field:
		if use.Field == path[0].field {
			proof.reach(use, path[1:])
		}
		return path[0].kind == externalField
	case *ssa.FieldAddr:
		if len(path) < 2 || path[0].kind != externalDeref || path[1].kind != externalField {
			return false
		}
		if use.Field == path[1].field {
			proof.reach(use, externalPrepend(path[2:], deref))
		}
		return true
	case *ssa.UnOp:
		proof.reach(use, path[1:])
		return use.Op == token.MUL && path[0].kind == externalDeref
	case *ssa.Index:
		proof.reach(use, path[1:])
		return path[0].kind == externalElement
	case *ssa.IndexAddr, *ssa.Slice:
		elements := path
		if externalPointer(value) {
			elements = path[1:]
		}
		if len(elements) == 0 || elements[0].kind != externalElement {
			return false
		}
		if address, ok := use.(*ssa.IndexAddr); ok {
			proof.reach(address, externalPrepend(elements[1:], deref))
		} else {
			proof.reach(use.(*ssa.Slice), elements)
		}
		return true
	case *ssa.MakeInterface:
		for _, reference := range *use.Referrers() {
			if _, debug := reference.(*ssa.DebugRef); !debug && !proof.decodes(use, reference) {
				return false
			}
		}
		return true
	case *ssa.Store:
		if use.Addr == value {
			return path[0].kind == externalDeref && proof.project(use.Val, path[1:]).known
		}
		proof.reach(use.Addr, externalPrepend(path, deref))
		return true
	case *ssa.MakeClosure:
		function, ok := use.Fn.(*ssa.Function)
		if !ok || closureEscapes(use) {
			return false
		}
		for index, binding := range use.Bindings {
			if binding == value {
				proof.reach(function.FreeVars[index], path)
			}
		}
		return true
	case *ssa.Return:
		return proof.aliasReturn(value, path, use)
	case ssa.CallInstruction:
		return proof.aliasCall(value, path, use)
	}
	return false
}

func (proof *externalInputProof) aliasCall(value ssa.Value, path []externalProjection, instruction ssa.CallInstruction) bool {
	common := instruction.Common()
	if builtin, ok := common.Value.(*ssa.Builtin); ok {
		switch builtin.Name() {
		case "len", "cap":
			return true
		case "append":
			result := instruction.Value()
			if result == nil || path[0].kind != externalElement {
				return false
			}
			proof.reach(result, path)
			for _, argument := range common.Args {
				if !proof.project(argument, path).known {
					return false
				}
			}
			return true
		}
		return false
	}
	function := common.StaticCallee()
	if function == nil || !proof.analyzer.flow.isApplication(function) || len(function.Blocks) == 0 || len(common.Args) != len(function.Params) {
		return false
	}
	for index, argument := range common.Args {
		if argument == value {
			proof.reach(function.Params[index], path)
		}
	}
	return true
}

func (proof *externalInputProof) aliasReturn(value ssa.Value, path []externalProjection, instruction *ssa.Return) bool {
	function := instruction.Parent()
	flow := proof.analyzer.flow
	if flow.escaped[function] || flow.invoked(function) || externalExported(function) {
		return false
	}
	for _, common := range flow.staticCalls[function] {
		call := proof.index.sites[common]
		if call == nil {
			return false
		}
		result := call.Value()
		if result == nil {
			continue
		}
		if len(instruction.Results) == 1 {
			proof.reach(result, path)
			continue
		}
		for _, reference := range *result.Referrers() {
			extract, ok := reference.(*ssa.Extract)
			if !ok {
				if _, debug := reference.(*ssa.DebugRef); debug {
					continue
				}
				return false
			}
			if instruction.Results[extract.Index] == value {
				proof.reach(extract, path)
			}
		}
	}
	return true
}
