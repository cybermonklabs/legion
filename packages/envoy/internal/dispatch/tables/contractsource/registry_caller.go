package contractsource

import (
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

const registryRowLimit = 1024

type registryRow struct {
	label    string
	labelled bool
	target   *ssa.Function
}

type registryModel struct {
	flow        *valueFlow
	array       *ssa.Alloc
	publication *ssa.Store
	rows        []registryRow
	stores      []*ssa.Store
	calls       []*registryCall
	holders     map[ssa.Value]*ssa.Store
	seen        map[ssa.Value]bool
	work        int
	depth       int
}

type registryIndex struct {
	stores map[*ssa.Store]*registryModel
	calls  map[*ssa.CallCommon]*registryCall
}

func (flow *valueFlow) registries() *registryIndex {
	if flow.registry != nil {
		return flow.registry
	}
	flow.registry = &registryIndex{stores: map[*ssa.Store]*registryModel{}, calls: map[*ssa.CallCommon]*registryCall{}}
	for _, publication := range flow.storeShapes[storeShape{}] {
		model := flow.registryAt(publication)
		if model == nil || !model.closed(publication.Addr) || !model.closed(model.array) || !model.complete() {
			continue
		}
		for _, store := range model.stores {
			flow.registry.stores[store] = model
		}
		for _, call := range model.calls {
			flow.registry.calls[call.common] = call
		}
	}
	return flow.registry
}

func (flow *valueFlow) registryAt(publication *ssa.Store) *registryModel {
	global, ok := publication.Addr.(*ssa.Global)
	if !ok || token.IsExported(global.Name()) || publication.Parent() != global.Pkg.Func("init") {
		return nil
	}
	slice, ok := publication.Val.(*ssa.Slice)
	if !ok || slice.Low != nil || slice.High != nil || slice.Max != nil {
		return nil
	}
	array, ok := slice.X.(*ssa.Alloc)
	if !ok {
		return nil
	}
	list, ok := array.Type().Underlying().(*types.Pointer).Elem().Underlying().(*types.Array)
	if !ok || list.Len() > registryRowLimit {
		return nil
	}
	record, ok := list.Elem().Underlying().(*types.Struct)
	if !ok || record.NumFields() != 2 {
		return nil
	}
	var labels, functions int
	for field := range record.Fields() {
		if types.Identical(field.Type(), types.Typ[types.String]) {
			labels++
		} else if _, function := field.Type().Underlying().(*types.Signature); function {
			functions++
		}
	}
	if labels != 1 || functions != 1 {
		return nil
	}
	return &registryModel{
		flow: flow, array: array, publication: publication, rows: make([]registryRow, list.Len()),
		holders: map[ssa.Value]*ssa.Store{}, seen: map[ssa.Value]bool{}, work: externalInputWork,
	}
}

func (model *registryModel) closed(value ssa.Value) bool {
	model.work--
	if model.work < 0 {
		return false
	}
	if model.seen[value] {
		return true
	}
	model.seen[value] = true
	if _, copied := value.Type().Underlying().(*types.Basic); copied {
		return true
	}
	model.depth++
	defer func() { model.depth-- }()
	if model.depth > externalInputDepth {
		return false
	}
	var references []ssa.Instruction
	if global, ok := value.(*ssa.Global); ok {
		references = model.flow.globalRefs[global]
	} else if value.Referrers() != nil {
		references = *value.Referrers()
	} else {
		return false
	}
	for _, reference := range references {
		model.work--
		if model.work < 0 || !model.closedUse(value, reference) {
			return false
		}
	}
	return true
}

func (model *registryModel) closedUse(value ssa.Value, use ssa.Instruction) bool {
	switch use := use.(type) {
	case *ssa.DebugRef, *ssa.BinOp:
		return true
	case *ssa.UnOp:
		return model.closed(use)
	case *ssa.Field:
		return model.closed(use)
	case *ssa.FieldAddr:
		return model.closed(use)
	case *ssa.IndexAddr:
		return model.closed(use)
	case *ssa.Slice:
		return model.closed(use)
	case *ssa.Store:
		if use == model.publication {
			return true
		}
		if use.Addr == value {
			return model.holders[value] == use || model.row(use)
		}
		holder, ok := use.Addr.(*ssa.Alloc)
		if !ok || model.holders[holder] != nil {
			return false
		}
		model.holders[holder] = use
		return model.closed(holder)
	case *ssa.Call:
		if builtin, ok := use.Common().Value.(*ssa.Builtin); ok {
			return builtin.Name() == "len" || builtin.Name() == "cap"
		}
		return use.Common().Value == value && model.dispatch(use)
	}
	return false
}

func (model *registryModel) row(store *ssa.Store) bool {
	if store.Parent() != model.publication.Parent() || store.Block() != model.publication.Block() {
		return false
	}
	for _, instruction := range store.Block().Instrs {
		if instruction == store {
			break
		}
		if instruction == model.publication {
			return false
		}
	}
	element, ok := store.Addr.(*ssa.IndexAddr)
	if !ok || element.X != model.array {
		return false
	}
	index, known := registryConstant(element.Index)
	if !known || index < 0 || index >= int64(len(model.rows)) {
		return false
	}
	load, ok := store.Val.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return false
	}
	literal, ok := load.X.(*ssa.Alloc)
	row := &model.rows[index]
	if !ok || row.labelled || row.target != nil || !registryOnly(*load.Referrers(), store) {
		return false
	}
	for _, use := range *literal.Referrers() {
		model.work--
		if model.work < 0 {
			return false
		}
		switch use := use.(type) {
		case *ssa.DebugRef:
		case *ssa.UnOp:
			if use != load {
				return false
			}
		case *ssa.FieldAddr:
			if !model.field(row, use) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (model *registryModel) field(row *registryRow, field *ssa.FieldAddr) bool {
	for _, use := range *field.Referrers() {
		if _, debug := use.(*ssa.DebugRef); debug {
			continue
		}
		store, ok := use.(*ssa.Store)
		if !ok || store.Addr != field {
			return false
		}
		if target, ok := store.Val.(*ssa.Function); ok && row.target == nil {
			row.target = target
			model.stores = append(model.stores, store)
			continue
		}
		label, known := constantSQL(store.Val)
		if !known || row.labelled {
			return false
		}
		row.label, row.labelled = label, true
	}
	return true
}

func registryOnly(uses []ssa.Instruction, only ssa.Instruction) bool {
	for _, use := range uses {
		if _, debug := use.(*ssa.DebugRef); !debug && use != only {
			return false
		}
	}
	return true
}

func (model *registryModel) complete() bool {
	labels := map[string]bool{}
	for _, row := range model.rows {
		if !row.labelled || row.target == nil || len(row.target.FreeVars) != 0 || len(row.target.Blocks) == 0 || !model.flow.isApplication(row.target) || labels[row.label] {
			return false
		}
		labels[row.label] = true
	}
	return len(model.rows) != 0 && len(model.calls) != 0 && model.work >= 0
}

func (flow *valueFlow) registryCalls(fn *ssa.Function) ([]*ssa.CallCommon, bool) {
	if len(flow.closures[fn]) != 0 || len(flow.functionUses[fn]) == 0 {
		return nil, false
	}
	var calls []*ssa.CallCommon
	models := map[*registryModel]bool{}
	for _, use := range flow.functionUses[fn] {
		store, ok := use.(*ssa.Store)
		if !ok {
			return nil, false
		}
		model := flow.registries().stores[store]
		if model == nil {
			return nil, false
		}
		if models[model] {
			continue
		}
		models[model] = true
		for _, call := range model.calls {
			calls = append(calls, call.common)
		}
	}
	return calls, len(calls) != 0
}

func registryConstant(value ssa.Value) (int64, bool) {
	literal, ok := value.(*ssa.Const)
	if !ok || literal.Value == nil {
		return 0, false
	}
	return constant.Int64Val(literal.Value)
}
