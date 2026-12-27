package contractsource

import (
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

type localWrite struct {
	value ssa.Value
	path  []int
	outer bool
}

type localVariable struct {
	address *ssa.Alloc
	path    []int
	capture *ssa.MakeClosure
}

func (t *textFlow) reaching(load *ssa.UnOp, path []int) ([]localWrite, bool) {
	local, known := t.localVariable(load.X)
	if !known {
		return nil, false
	}
	local.path = append(local.path, path...)
	writes, known := localWrites(local.address, local.path)
	if !known {
		return nil, false
	}
	if local.capture == nil {
		return writesBefore(local, writes, load), true
	}
	reached := writesBefore(local, writes, local.capture)
	for _, write := range writes {
		if canPrecede(local.capture, write) || write.Block() == local.capture.Block() && slices.ContainsFunc(write.Block().Succs, func(next *ssa.BasicBlock) bool { return blockReaches(next, write.Block()) }) {
			reached = append(reached, written(local.path, write))
		}
	}
	for index := range reached {
		reached[index].outer = true
	}
	return reached, true
}

func (t *textFlow) localVariable(address ssa.Value) (localVariable, bool) {
	var local localVariable
	for {
		switch at := address.(type) {
		case *ssa.FieldAddr:
			local.path = append(local.path, at.Field)
			address = at.X
			continue
		case *ssa.FreeVar:
			closures := t.flow.closures[at.Parent()]
			if len(closures) != 1 {
				return local, false
			}
			local.capture = closures[0]
			address = closures[0].Bindings[slices.Index(at.Parent().FreeVars, at)]
			continue
		case *ssa.Alloc:
			slices.Reverse(local.path)
			local.address = at
			return local, true
		}
		return local, false
	}
}

func localWrites(variable ssa.Value, path []int) ([]*ssa.Store, bool) {
	var writes []*ssa.Store
	var uses func(ssa.Value, []int, bool) bool
	uses = func(address ssa.Value, at []int, captured bool) bool {
		for _, reference := range *address.Referrers() {
			switch reference := reference.(type) {
			case *ssa.DebugRef:
			case *ssa.UnOp:
				if reference.Op != token.MUL {
					return false
				}
			case *ssa.FieldAddr:
				if !uses(reference, append(slices.Clone(at), reference.Field), captured) {
					return false
				}
			case *ssa.MakeClosure:
				for index, binding := range reference.Bindings {
					if binding == address && !uses(reference.Fn.(*ssa.Function).FreeVars[index], at, true) {
						return false
					}
				}
			case *ssa.Store:
				if reference.Addr != address || captured {
					return false
				}
				if len(at) <= len(path) && slices.Equal(at, path[:len(at)]) {
					writes = append(writes, reference)
				}
			default:
				return false
			}
		}
		return true
	}
	return writes, uses(variable, nil, false)
}

func written(path []int, write *ssa.Store) localWrite {
	depth := 0
	for address, inside := write.Addr.(*ssa.FieldAddr); inside; address, inside = address.X.(*ssa.FieldAddr) {
		depth++
	}
	return localWrite{value: write.Val, path: path[depth:]}
}

func writesBefore(local localVariable, writes []*ssa.Store, before ssa.Instruction) []localWrite {
	var reached []localWrite
	found, seen := map[ssa.Instruction]bool{}, map[*ssa.BasicBlock]bool{}
	var follow func(*ssa.BasicBlock, int)
	follow = func(block *ssa.BasicBlock, limit int) {
		for index := limit - 1; index >= 0; index-- {
			instruction := block.Instrs[index]
			store, writing := instruction.(*ssa.Store)
			if writing = writing && slices.Contains(writes, store); !writing && instruction != ssa.Instruction(local.address) {
				continue
			}
			if !found[instruction] {
				found[instruction] = true
				if writing {
					reached = append(reached, written(local.path, store))
				} else {
					reached = append(reached, localWrite{})
				}
			}
			return
		}
		for _, previous := range block.Preds {
			if !seen[previous] {
				seen[previous] = true
				follow(previous, len(previous.Instrs))
			}
		}
	}
	follow(before.Block(), slices.Index(before.Block().Instrs, before))
	return reached
}

func (t *textFlow) listed(address ssa.Value, path []int) ([]localWrite, bool) {
	for {
		field, inside := address.(*ssa.FieldAddr)
		if !inside {
			break
		}
		path = append([]int{field.Field}, path...)
		address = field.X
	}
	element, ok := address.(*ssa.IndexAddr)
	if !ok || len(path) == 0 {
		return nil, false
	}
	load, ok := element.X.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return nil, false
	}
	global, ok := load.X.(*ssa.Global)
	if !ok {
		return nil, false
	}
	array, size := t.initialList(global)
	if array == nil {
		return nil, false
	}
	var reached []localWrite
	filled := map[int64]bool{}
	for _, use := range *array.Referrers() {
		place, ok := use.(*ssa.IndexAddr)
		if !ok {
			continue
		}
		index, ok := place.Index.(*ssa.Const)
		if !ok {
			return nil, false
		}
		writes, known := localWrites(place, path)
		if !known {
			return nil, false
		}
		for _, write := range writes {
			reached = append(reached, written(path, write))
			reached[len(reached)-1].outer = true
		}
		filled[index.Int64()] = filled[index.Int64()] || len(writes) != 0
	}
	for index := range size {
		if !filled[index] {
			return append(reached, localWrite{}), true
		}
	}
	return reached, true
}

func (t *textFlow) initialList(global *ssa.Global) (*ssa.Alloc, int64) {
	var made *ssa.Slice
	for _, use := range t.flow.globalRefs[global] {
		switch use := use.(type) {
		case *ssa.DebugRef:
		case *ssa.UnOp:
			if use.Op != token.MUL || !t.flow.keepsElements(use, nil) {
				return nil, 0
			}
		case *ssa.Store:
			list, ok := use.Val.(*ssa.Slice)
			if !ok || made != nil || use.Addr != global || use.Parent().Synthetic != "package initializer" || list.Low != nil || list.High != nil {
				return nil, 0
			}
			made = list
		default:
			return nil, 0
		}
	}
	if made == nil {
		return nil, 0
	}
	array, ok := made.X.(*ssa.Alloc)
	if !ok || slices.ContainsFunc(*array.Referrers(), func(use ssa.Instruction) bool {
		_, place := use.(*ssa.IndexAddr)
		_, debug := use.(*ssa.DebugRef)
		return !place && !debug && use != made
	}) {
		return nil, 0
	}
	return array, array.Type().Underlying().(*types.Pointer).Elem().Underlying().(*types.Array).Len()
}
