package errortext

import (
	"go/token"
	"go/types"
	"math/bits"
	"slices"

	"golang.org/x/tools/go/ssa"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// A refusalWriterFact marks a function that writes a refusal whose message it takes from its own
// parameters, as unavailable does with its message and writeAmbiguousTarget with the message and
// candidates of its body, or that builds one and returns it, as parseRequestRef returns the
// refusal errorf builds from the value it reads. A call to it is a sink like the writer it wraps:
// the text of the arguments named here must not be error text. The fact crosses packages for an
// exported function.
type refusalWriterFact struct {
	// Message holds the parameters whose text reaches the refusal: bit i is the call's
	// argument i, not counting a method's receiver, as sink.message counts.
	Message flow
	// Code is the argument that names the refusal's code, -1 where the code is fixed, or
	// where the function writes more than one.
	Code int
	// Fixed is the name of the code the function always writes, where Code is -1.
	Fixed string
	// Returns holds the results that carry each refusal the function makes, as sink.returns
	// does: 0 where it writes one, or one leaves it otherwise.
	Returns uint64
}

func (*refusalWriterFact) AFact()         {}
func (*refusalWriterFact) String() string { return "writes a refusal from its parameters" }

// sink is the sink of a call to the function.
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

// writer is what is known of callee as a function that writes a refusal from its parameters:
// found in this package by deriveWriters, or from the fact of the package that declares it.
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

// deriveWriters finds the functions of the package that write a refusal from their parameters:
// one whose refusal sink at sites takes its message from the function's parameters. A function
// that passes its parameters on to a wrapper found by an earlier round is found by the next, so
// the caller repeats it, with the sites that now include the calls to that wrapper, until it
// learns nothing. A function the writers are named for (directSink) is a sink already.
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
				// Bit i of the flow is parameter i of fn, a method's receiver first.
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

// writtenCode is the code the refusal at s, whose sink counts args, names: the argument of fn
// that holds it where the site takes it from one of fn's own parameters, else the name it is
// written with.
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

// addWriter records that obj writes a refusal from the parameters message names, with the code
// the refusal names, or returns it by the results returns names. A function that writes several
// codes names none, and one that writes any refusal returns none. It reports whether that changed
// what is known of obj.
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

// returned is the results of fn that carry the refusals it makes: 0 where it writes one, or one
// leaves it another way, to a call, a store or a function literal of its own, which might write it.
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

// makesRefusal reports whether fn, or a function literal in it, writes or builds a refusal.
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

// builtValue is the refusal the site at inst builds: the value of a call, or the allocation an
// apiError literal stores its fields into; nil for a go or defer statement, whose value no one
// reads.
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

// dropped reports whether the refusal the site at inst builds goes nowhere: no write, return or
// other call reads it, as when its caller checks err != nil and moves on. Such a site answers no
// refusal.
func dropped(inst ssa.Instruction, s sink) bool {
	built := builtValue(inst)
	if s.returns == 0 || built == nil {
		return false
	}
	results, other := refusalUses(built, s.returns)
	return results == 0 && !other
}

// refusalUses is where the refusal built, in the results held names, goes in the function that
// builds it: the results of that function it is returned as, and whether anything else reads it.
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
				// A comparison, as err != nil makes, reads none of the refusal.
			case *ssa.FieldAddr:
				// Nor does a field written, as an apiError literal writes its own; a field read
				// does.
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
				// A literal of the value type is loaded from its allocation.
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

// fieldWritten reports whether field is only stored into.
func fieldWritten(field *ssa.FieldAddr) bool {
	for _, use := range *field.Referrers() {
		if store, ok := use.(*ssa.Store); !ok || store.Addr != field {
			return false
		}
	}
	return true
}

// exportWriters makes the writers that another package can call known to the packages that
// import this one.
func (a *analysisState) exportWriters() {
	for obj, w := range a.writers {
		if obj.Exported() {
			a.pass.ExportObjectFact(obj, w)
		}
	}
}
