package contractsource

import (
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

type liveEdges map[[2]*ssa.BasicBlock]bool

func (r *textReader) live(frame *textFrame) liveEdges {
	if frame == nil {
		return nil
	}
	if edges, known := r.t.live[frame]; known {
		return edges
	}
	r.t.live[frame] = nil
	target := frame.call.Common().StaticCallee()
	edges := liveEdges{}
	pending := []*ssa.BasicBlock{target.Blocks[0]}
	if target.Recover != nil {
		pending = append(pending, target.Recover)
	}
	reached := map[*ssa.BasicBlock]bool{}
	for len(pending) != 0 {
		block := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if reached[block] {
			continue
		}
		reached[block] = true
		next := block.Succs
		if condition, ok := block.Instrs[len(block.Instrs)-1].(*ssa.If); ok {
			if holds, decided := r.decide(condition.Cond, frame); decided && holds {
				next = next[:1]
			} else if decided {
				next = next[1:]
			}
		}
		for _, to := range next {
			edges[[2]*ssa.BasicBlock{block, to}] = true
			pending = append(pending, to)
		}
	}
	for block := range reached {
		edges[[2]*ssa.BasicBlock{nil, block}] = true
	}
	r.t.live[frame] = edges
	return edges
}

func (edges liveEdges) runs(block *ssa.BasicBlock) bool {
	return edges == nil || edges[[2]*ssa.BasicBlock{nil, block}]
}

func (edges liveEdges) takes(from, to *ssa.BasicBlock) bool {
	return edges == nil || edges[[2]*ssa.BasicBlock{from, to}]
}

func emptied(phi *ssa.Phi, index int) bool {
	from, to := phi.Block().Preds[index], phi.Block()
	branch, ok := from.Instrs[len(from.Instrs)-1].(*ssa.If)
	if !ok || from.Succs[0] == from.Succs[1] {
		return false
	}
	compared, ok := branch.Cond.(*ssa.BinOp)
	if !ok || !textType(phi.Type()) {
		return false
	}
	zero, ok := compared.Y.(*ssa.Const)
	if !ok || zero.Value == nil {
		return false
	}
	measured := compared.X
	if call, ok := measured.(*ssa.Call); ok && constant.Compare(constant.ToInt(zero.Value), token.EQL, constant.MakeInt64(0)) {
		if builtin, ok := call.Call.Value.(*ssa.Builtin); ok && builtin.Name() == "len" {
			measured = call.Call.Args[0]
		}
	} else if zero.Value.Kind() != constant.String || constant.StringVal(zero.Value) != "" {
		return false
	}
	switch compared.Op {
	case token.EQL:
		return measured == phi.Edges[index] && from.Succs[0] == to
	case token.NEQ, token.GTR:
		return measured == phi.Edges[index] && from.Succs[1] == to
	}
	return false
}

func (r *textReader) decide(condition ssa.Value, frame *textFrame) (holds, decided bool) {
	switch value := condition.(type) {
	case *ssa.UnOp:
		if value.Op == token.NOT {
			holds, decided = r.decide(value.X, frame)
			return !holds, decided
		}
	case *ssa.BinOp:
		if value.Op != token.EQL && value.Op != token.NEQ {
			return false, false
		}
		left, known := r.settled(framedValue{value.X, frame}, nil, 0)
		if !known {
			return false, false
		}
		right, known := r.settled(framedValue{value.Y, frame}, nil, 0)
		if !known {
			return false, false
		}
		left, right = zeroed(left, value.X.Type()), zeroed(right, value.Y.Type())
		if left == nil || right == nil {
			return (left == nil && right == nil) == (value.Op == token.EQL), left == nil && right == nil
		}
		return left.Kind() == right.Kind() && constant.Compare(left, value.Op, right), left.Kind() == right.Kind()
	}
	fixed, known := r.settled(framedValue{condition, frame}, nil, 0)
	if fixed = zeroed(fixed, condition.Type()); !known || fixed == nil || fixed.Kind() != constant.Bool {
		return false, false
	}
	return constant.BoolVal(fixed), true
}

const settledDepth = 12

func (r *textReader) settled(at framedValue, path []int, depth int) (constant.Value, bool) {
	if at.value == nil {
		return nil, true
	}
	if len(path) == 0 {
		if literal, ok := at.value.(*ssa.Const); ok {
			return literal.Value, true
		}
		if text, ok := foldText(at.value, 0); ok {
			return constant.MakeString(text), true
		}
	}
	steps, known := r.step(at, path)
	if !known || len(steps) != 1 || depth == settledDepth {
		return nil, false
	}
	return r.settled(steps[0].framedValue, steps[0].path, depth+1)
}

func zeroed(value constant.Value, typ types.Type) constant.Value {
	basic, ok := typ.Underlying().(*types.Basic)
	if value != nil || !ok {
		return value
	}
	switch {
	case basic.Info()&types.IsString != 0:
		return constant.MakeString("")
	case basic.Info()&types.IsBoolean != 0:
		return constant.MakeBool(false)
	case basic.Info()&types.IsInteger != 0:
		return constant.MakeInt64(0)
	}
	return nil
}
