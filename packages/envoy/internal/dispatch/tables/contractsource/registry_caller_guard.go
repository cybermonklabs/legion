package contractsource

import (
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

type registryCall struct {
	model    *registryModel
	common   *ssa.CallCommon
	input    ssa.Value
	position int64
}

func (model *registryModel) dispatch(call *ssa.Call) bool {
	common, block := call.Common(), call.Block()
	record, loaded, ok := registryRecord(common.Value)
	if !ok || loaded.Block() != block || slices.Contains(common.Args, common.Value) || len(block.Preds) != 1 {
		return false
	}
	guard := block.Preds[0]
	branch, ok := guard.Instrs[len(guard.Instrs)-1].(*ssa.If)
	if !ok {
		return false
	}
	comparison, ok := branch.Cond.(*ssa.BinOp)
	if !ok || !(comparison.Op == token.EQL && guard.Succs[0] == block || comparison.Op == token.NEQ && guard.Succs[1] == block) {
		return false
	}
	label, element := comparison.X, comparison.Y
	labelled, compared, ok := registryRecord(label)
	if !ok || labelled != record {
		labelled, compared, ok = registryRecord(element)
		element = label
	}
	if !ok || labelled != record || compared.Block() != guard || !model.unchanged(record, compared, block) {
		return false
	}
	input, position, ok := registryElement(element)
	if !ok || position != 0 || !registryReturns(call) {
		return false
	}
	model.calls = append(model.calls, &registryCall{model: model, common: common, input: input, position: position})
	return true
}

func registryRecord(value ssa.Value) (ssa.Value, ssa.Instruction, bool) {
	switch value := value.(type) {
	case *ssa.Field:
		return value.X, value, true
	case *ssa.UnOp:
		if field, ok := value.X.(*ssa.FieldAddr); ok && value.Op == token.MUL {
			return field.X, value, true
		}
	}
	return nil, nil, false
}

func registryElement(value ssa.Value) (ssa.Value, int64, bool) {
	load, ok := value.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return nil, 0, false
	}
	address, ok := load.X.(*ssa.IndexAddr)
	if !ok {
		return nil, 0, false
	}
	position, known := registryConstant(address.Index)
	return address.X, position, known
}

func (model *registryModel) unchanged(record ssa.Value, compared ssa.Instruction, dispatched *ssa.BasicBlock) bool {
	if _, local := record.(*ssa.Alloc); !local {
		return true
	}
	store := model.holders[record]
	if store == nil || store.Block() == dispatched {
		return false
	}
	guard := compared.Block()
	if store.Block() != guard && !store.Block().Dominates(guard) {
		return false
	}
	return store.Block() != guard || slices.Index(guard.Instrs, ssa.Instruction(store)) < slices.Index(guard.Instrs, compared)
}

func registryReturns(call *ssa.Call) bool {
	instructions := call.Block().Instrs
	for _, instruction := range instructions[slices.Index(instructions, ssa.Instruction(call))+1:] {
		switch instruction.(type) {
		case *ssa.DebugRef, *ssa.Extract:
		case *ssa.Return:
			return true
		default:
			return false
		}
	}
	return false
}

func (call *registryCall) excludes(argument ssa.Value) bool {
	tail, ok := argument.(*ssa.Slice)
	if !ok || tail.X != call.input || tail.Low == nil {
		return false
	}
	low, known := registryConstant(tail.Low)
	strings, slice := tail.Type().Underlying().(*types.Slice)
	if !slice || !types.Identical(strings.Elem(), types.Typ[types.String]) {
		return false
	}
	return known && low > call.position
}
