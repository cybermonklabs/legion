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
// candidates of its body. A call to it is a sink like the writer it wraps: the text of the
// arguments named here must not be error text. The fact crosses packages for an exported function.
type refusalWriterFact struct {
	// Message holds the parameters whose text reaches the refusal: bit i is the call's
	// argument i, not counting a method's receiver, as sink.message counts.
	Message flow
	// Code is the argument that names the refusal's code, -1 where the code is fixed, or
	// where the function writes more than one.
	Code int
	// Fixed is the name of the code the function always writes, where Code is -1.
	Fixed string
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
		for _, block := range fn.Blocks {
			for _, inst := range block.Instrs {
				call, ok := inst.(ssa.CallInstruction)
				if !ok {
					continue
				}
				s, ok := sites[call.Pos()]
				if !ok || s.sink.kind == logSink || s.sink.message < 0 {
					continue
				}
				found := a.sinkFlow(fn, call.Common(), s, false)
				// Bit i of the flow is parameter i of fn, a method's receiver first.
				message := flow{Inputs: found.Inputs >> receiver, Formatted: found.Formatted >> receiver}
				if message == (flow{}) {
					continue
				}
				code, fixed := a.writtenCode(fn, call.Common(), s, receiver)
				learned = a.addWriter(obj, message, code, fixed) || learned
			}
		}
	}
	return learned
}

// writtenCode is the code the refusal at s names: the argument of fn that holds it where the call
// takes it from one of fn's own parameters, else the name it is written with.
func (a *analysisState) writtenCode(fn *ssa.Function, call *ssa.CallCommon, s site, receiver int) (code int, fixed string) {
	if s.sink.code < 0 {
		return -1, s.sink.fixed
	}
	args := call.Args
	if !call.IsInvoke() && call.Signature().Recv() != nil {
		args = args[1:]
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
// the refusal names. A function that writes several codes names none. It reports whether that
// changed what is known of obj.
func (a *analysisState) addWriter(obj *types.Func, message flow, code int, fixed string) bool {
	w := a.writers[obj]
	if w == nil {
		a.writers[obj] = &refusalWriterFact{Message: message, Code: code, Fixed: fixed}
		return true
	}
	next := *w
	next.Message = w.Message.or(message)
	if code != w.Code || fixed != w.Fixed {
		next.Code, next.Fixed = -1, ""
	}
	if next == *w {
		return false
	}
	*w = next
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
