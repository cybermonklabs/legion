package errortext

import (
	"go/token"
	"go/types"
	"math/bits"
	"slices"

	"golang.org/x/tools/go/ssa"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

type refusalWriterFact struct {
	Message flow
	Code    int
	Fixed   string
	Returns uint64
}

func (*refusalWriterFact) AFact()         {}
func (*refusalWriterFact) String() string { return "writes a refusal from its parameters" }

func (w *refusalWriterFact) sink() sink {
	return sink{
		message: bits.TrailingZeros64(w.Message.Inputs | w.Message.Formatted),
		code:    w.Code,
		kind:    wrapperSink,
		fixed:   w.Fixed,
		writer:  w,
		returns: w.Returns,
	}
}

func (a *analysisState) writer(callee *types.Func) *refusalWriterFact {
	callee = callee.Origin()
	if w := a.writers[callee]; w != nil {
		return w
	}
	if callee.Pkg() == a.pass.Pkg || !report.InModule(callee.Pkg().Path()) {
		return nil
	}
	w, known := a.writerImports[callee]
	if !known {
		var fact refusalWriterFact
		if a.pass.ImportObjectFact(callee, &fact) {
			w = &fact
		}
		a.writerImports[callee] = w
	}
	return w
}

func (a *analysisState) deriveWriters(functions []*ssa.Function, sites map[token.Pos]site) (learned bool) {
	for _, fn := range functions {
		obj, _ := fn.Object().(*types.Func)
		if fn.Parent() != nil || obj == nil {
			continue
		}
		if _, direct := directSink(obj, 0); direct {
			continue
		}
		receiver := 0
		if fn.Signature.Recv() != nil {
			receiver = 1
		}
		returns, known := uint64(0), false
		for _, block := range fn.Blocks {
			for _, inst := range block.Instrs {
				s, args, ok := siteOf(inst, sites)
				if !ok || s.sink.kind == logSink || s.sink.message < 0 {
					continue
				}
				found := a.sinkFlow(fn, args, s, false)
				message := flow{Inputs: found.Inputs >> receiver, Formatted: found.Formatted >> receiver}
				if message == (flow{}) {
					continue
				}
				if !known {
					returns, known = returned(fn, sites), true
				}
				code, fixed := a.writtenCode(fn, args, s, receiver)
				learned = a.addWriter(obj, message, code, fixed, returns) || learned
			}
		}
	}
	return learned
}

func (a *analysisState) writtenCode(fn *ssa.Function, args []ssa.Value, s site, receiver int) (code int, fixed string) {
	if s.sink.code < 0 {
		return -1, s.sink.fixed
	}
	if s.sink.code < len(args) {
		if param, ok := args[s.sink.code].(*ssa.Parameter); ok {
			if i := slices.Index(fn.Params, param); i >= receiver {
				return i - receiver, ""
			}
		}
	}
	return -1, siteCode(a.pass, s)
}

func (a *analysisState) addWriter(obj *types.Func, message flow, code int, fixed string, returns uint64) bool {
	w := a.writers[obj]
	if w == nil {
		a.writers[obj] = &refusalWriterFact{Message: message, Code: code, Fixed: fixed, Returns: returns}
		return true
	}
	next := *w
	next.Message = w.Message.or(message)
	if code != w.Code || fixed != w.Fixed {
		next.Code, next.Fixed = -1, ""
	}
	if returns == 0 || w.Returns == 0 {
		next.Returns = 0
	} else {
		next.Returns |= returns
	}
	if next == *w {
		return false
	}
	*w = next
	return true
}

func returned(fn *ssa.Function, sites map[token.Pos]site) (results uint64) {
	if slices.ContainsFunc(fn.AnonFuncs, func(anon *ssa.Function) bool { return makesRefusal(anon, sites) }) {
		return 0
	}
	for _, block := range fn.Blocks {
		for _, inst := range block.Instrs {
			s, _, ok := siteOf(inst, sites)
			if !ok || s.sink.kind == logSink {
				continue
			}
			built := builtValue(inst)
			if built == nil || s.sink.returns == 0 {
				return 0
			}
			reached, other := refusalUses(built, s.sink.returns)
			if other {
				return 0
			}
			results |= reached
		}
	}
	return results
}

func makesRefusal(fn *ssa.Function, sites map[token.Pos]site) bool {
	for _, block := range fn.Blocks {
		for _, inst := range block.Instrs {
			if s, _, ok := siteOf(inst, sites); ok && s.sink.kind != logSink {
				return true
			}
		}
	}
	return slices.ContainsFunc(fn.AnonFuncs, func(anon *ssa.Function) bool { return makesRefusal(anon, sites) })
}

func builtValue(inst ssa.Instruction) ssa.Value {
	switch inst := inst.(type) {
	case *ssa.Call:
		return inst
	case *ssa.Store:
		if field, ok := inst.Addr.(*ssa.FieldAddr); ok {
			return field.X
		}
	}
	return nil
}

func dropped(inst ssa.Instruction, s sink) bool {
	built := builtValue(inst)
	if s.returns == 0 || built == nil {
		return false
	}
	results, other := refusalUses(built, s.returns)
	return results == 0 && !other
}

func refusalUses(built ssa.Value, held uint64) (results uint64, other bool) {
	var values []ssa.Value
	if _, tuple := built.Type().(*types.Tuple); !tuple {
		values = append(values, built)
	} else {
		for _, inst := range *built.Referrers() {
			if extract, ok := inst.(*ssa.Extract); ok && held&(1<<extract.Index) != 0 {
				values = append(values, extract)
			}
		}
	}
	seen := make(map[ssa.Value]bool)
	for len(values) != 0 {
		value := values[len(values)-1]
		values = values[:len(values)-1]
		if seen[value] {
			continue
		}
		seen[value] = true
		for _, inst := range *value.Referrers() {
			switch inst := inst.(type) {
			case *ssa.BinOp:
			case *ssa.FieldAddr:
				other = other || !fieldWritten(inst)
			case *ssa.Return:
				for i, result := range inst.Results {
					if result == value {
						results |= 1 << i
					}
				}
			case *ssa.UnOp:
				if inst.Op != token.MUL {
					other = true
					continue
				}
				values = append(values, inst)
			case *ssa.MakeInterface, *ssa.ChangeInterface, *ssa.ChangeType, *ssa.Phi:
				values = append(values, inst.(ssa.Value))
			default:
				other = true
			}
		}
	}
	return results, other
}

func fieldWritten(field *ssa.FieldAddr) bool {
	for _, use := range *field.Referrers() {
		if store, ok := use.(*ssa.Store); !ok || store.Addr != field {
			return false
		}
	}
	return true
}

func (a *analysisState) exportWriters() {
	for obj, w := range a.writers {
		if obj.Exported() {
			a.pass.ExportObjectFact(obj, w)
		}
	}
}
