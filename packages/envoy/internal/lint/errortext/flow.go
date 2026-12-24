package errortext

import (
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/ssa"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

var errorInterface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

// A flow records either an error-text source in the function itself or the
// parameters and closure bindings from which the result takes its text.
type flow struct {
	Source    bool
	Inputs    uint64
	Formatted uint64
}

func (f flow) or(other flow) flow {
	return flow{f.Source || other.Source, f.Inputs | other.Inputs, f.Formatted | other.Formatted}
}

type errorTextFact struct{ Results []flow }

func (*errorTextFact) AFact()         {}
func (*errorTextFact) String() string { return "returns error text" }

type analysisState struct {
	pass          *analysis.Pass
	returns       map[*ssa.Function][]flow
	imports       map[*types.Func][]flow
	closures      map[*ssa.Function]*ssa.MakeClosure
	calls         map[token.Pos]*ssa.Call            // the package's calls, by their opening parenthesis
	stores        map[token.Pos]*ssa.Store           // the package's stores into a field, by their position
	writers       map[*types.Func]*refusalWriterFact // functions of this package that write a refusal from their parameters
	writerImports map[*types.Func]*refusalWriterFact // the same, read from the facts of the packages this one imports
}

// summaries finds a fixed point for functions in the same package, including
// recursive helpers. Facts for imported functions are already available.
func (a *analysisState) summaries(functions []*ssa.Function) {
	for changed := true; changed; {
		changed = false
		for _, fn := range functions {
			sig := fn.Signature.Results()
			if sig.Len() == 0 {
				continue
			}
			for _, b := range fn.Blocks {
				ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return)
				if !ok {
					continue
				}
				for i, value := range ret.Results {
					if !canCarryText(sig.At(i).Type()) {
						continue
					}
					found := a.trace(fn, value)
					if found == (flow{}) {
						continue
					}
					current := a.returns[fn]
					if current == nil {
						current = make([]flow, sig.Len())
						a.returns[fn] = current
					}
					if next := current[i].or(found); next != current[i] {
						current[i] = next
						changed = true
					}
				}
			}
		}
	}
	for fn, results := range a.returns {
		obj, ok := fn.Object().(*types.Func)
		if !ok || obj.Pkg() != a.pass.Pkg {
			continue
		}
		for i, f := range results {
			if f != (flow{}) && (isString(fn.Signature.Results().At(i).Type()) || obj.Exported() && f.Source) {
				a.pass.ExportObjectFact(obj, &errorTextFact{Results: results})
				break
			}
		}
	}
}

func isString(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsString != 0
}

func canCarryText(t types.Type) bool {
	switch t := t.Underlying().(type) {
	case *types.Basic:
		return t.Info()&types.IsString != 0
	case *types.Interface, *types.Map, *types.Struct, *types.Pointer, *types.Slice, *types.Array:
		return true
	}
	return false
}

func (a *analysisState) trace(fn *ssa.Function, values ...ssa.Value) flow {
	q := trace{analysis: a, fn: fn, seen: make(map[visit]bool)}
	return q.values(values)
}

type trace struct {
	analysis *analysisState
	fn       *ssa.Function
	seen     map[visit]bool
	format   bool
	concrete bool // inspect actual enclosing closure bindings at a sink
}

type visit struct {
	value  ssa.Value
	format bool // formatting an error value itself can also expose its text
}

func (q *trace) values(values []ssa.Value) (found flow) {
	for _, v := range values {
		found = found.or(q.value(v))
	}
	return found
}

func (q *trace) value(v ssa.Value) flow {
	key := visit{v, q.format}
	if v == nil || q.seen[key] {
		return flow{}
	}
	q.seen[key] = true
	if q.format && errorValue(v) {
		return flow{Source: true}
	}
	switch v := v.(type) {
	case *ssa.Parameter:
		if canCarryText(v.Type()) {
			for i, p := range q.fn.Params {
				if p == v {
					return q.input(i)
				}
			}
		}
	case *ssa.FreeVar:
		if canCarryText(v.Type()) {
			for i, free := range q.fn.FreeVars {
				if free == v {
					if q.concrete {
						if closure := q.analysis.closures[q.fn]; closure != nil {
							outer := *q
							outer.fn = closure.Parent()
							return outer.value(closure.Bindings[i])
						}
					}
					return q.input(len(q.fn.Params) + i)
				}
			}
		}
	case *ssa.Call:
		return q.call(&v.Call, 0)
	case *ssa.Extract:
		if !canCarryText(v.Type()) {
			return flow{}
		}
		if call, ok := v.Tuple.(*ssa.Call); ok {
			return q.call(&call.Call, v.Index)
		}
		return q.value(v.Tuple)
	case *ssa.ChangeInterface:
		return q.value(v.X)
	case *ssa.ChangeType:
		return q.value(v.X)
	case *ssa.Convert:
		if canCarryText(v.Type()) {
			return q.value(v.X)
		}
	case *ssa.MultiConvert:
		if canCarryText(v.Type()) {
			return q.value(v.X)
		}
	case *ssa.MakeInterface:
		return q.value(v.X)
	case *ssa.TypeAssert:
		return q.value(v.X)
	case *ssa.Phi:
		return q.values(v.Edges)
	case *ssa.BinOp:
		if v.Op == token.ADD && isString(v.Type()) {
			return q.arg(v.X).or(q.arg(v.Y))
		}
	case *ssa.UnOp:
		if v.Op == token.MUL && canCarryText(v.Type()) {
			return q.value(v.X)
		}
	case *ssa.Slice:
		return q.value(v.X)
	case *ssa.Lookup:
		return q.value(v.X)
	case *ssa.Index:
		return q.value(v.X)
	case *ssa.IndexAddr:
		return q.stores(v)
	case *ssa.Field:
		return q.field(v.X, v.Field)
	case *ssa.FieldAddr:
		return q.field(v.X, v.Field).or(q.stores(v))
	case *ssa.Alloc, *ssa.MakeSlice, *ssa.MakeMap, *ssa.Global:
		return q.stores(v)
	}
	return flow{}
}

func (q *trace) input(i int) flow {
	if q.format {
		return flow{Formatted: 1 << i}
	}
	return flow{Inputs: 1 << i}
}

func (q *trace) stores(addr ssa.Value) (found flow) {
	if addr.Referrers() == nil {
		return found
	}
	for _, inst := range *addr.Referrers() {
		switch inst := inst.(type) {
		case *ssa.Store:
			if inst.Addr == addr {
				found = found.or(q.value(inst.Val))
			}
		case *ssa.FieldAddr:
			if inst.X == addr {
				found = found.or(q.stores(inst))
			}
		case *ssa.IndexAddr:
			if inst.X == addr {
				found = found.or(q.stores(inst))
			}
		case *ssa.MapUpdate:
			if inst.Map == addr {
				found = found.or(q.value(inst.Value))
			}
		case *ssa.Slice:
			// Index stores can address a slice view of the allocation.
			if inst.X == addr {
				found = found.or(q.stores(inst))
			}
		}
	}
	return found
}

func (q *trace) field(base ssa.Value, index int) flow {
	pkg, name := namedType(base.Type())
	t := base.Type().Underlying()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem().Underlying()
	}
	field := t.(*types.Struct).Field(index).Name()
	switch {
	case pkg == report.APIPackage && name == "brokerRefusalV2" && field == "Error":
		return flow{Source: true} // decoded secrets broker text
	case pkg == report.DispatchPrefix+"cipher" && name == "Error" && field == "Body":
		return flow{Source: true} // raw secrets broker answer
	case pkg == report.DispatchPrefix+"githubapp" && (name == "StatusError" || name == "RateLimitError") && field == "Body":
		return flow{Source: true} // raw GitHub answer
	case pkg == "github.com/jackc/pgx/v5/pgconn" && name == "PgError":
		switch field {
		case "Message", "Detail", "Hint", "Where", "InternalQuery":
			return flow{Source: true} // Postgres's words about a failed call
		}
	}
	// SSA can create separate FieldAddr instructions for the store and load.
	// Match the field, not all the content of its owning struct.
	var found flow
	if refs := base.Referrers(); refs != nil {
		for _, inst := range *refs {
			if addr, ok := inst.(*ssa.FieldAddr); ok && addr.Field == index {
				found = found.or(q.stores(addr))
			}
		}
	}
	return found
}

func namedType(t types.Type) (pkg, name string) {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	if n, ok := t.(*types.Named); ok && n.Obj().Pkg() != nil {
		return n.Obj().Pkg().Path(), n.Obj().Name()
	}
	return "", ""
}

func errorValue(v ssa.Value) bool {
	for {
		if types.Implements(v.Type(), errorInterface) {
			c, ok := v.(*ssa.Const)
			return !ok || !c.IsNil()
		}
		switch v0 := v.(type) {
		case *ssa.MakeInterface:
			v = v0.X
		case *ssa.ChangeInterface:
			v = v0.X
		default:
			return false
		}
	}
}

func (q *trace) arg(v ssa.Value) flow {
	previous := q.format
	q.format = true
	found := q.value(v)
	q.format = previous
	return found
}

func (q *trace) call(call *ssa.CallCommon, result int) flow {
	fn := call.StaticCallee()
	if call.IsInvoke() {
		if call.Method.Name() == "Error" && types.Implements(call.Value.Type(), errorInterface) {
			return flow{Source: true}
		}
		return flow{}
	}
	if builtin, ok := call.Value.(*ssa.Builtin); ok {
		if builtin.Name() == "append" {
			return q.values(call.Args)
		}
		return flow{}
	}
	if fn == nil {
		return flow{}
	}
	obj, _ := fn.Object().(*types.Func)
	if obj != nil && obj.Pkg() != nil {
		pkg, name := obj.Pkg().Path(), obj.Name()
		if recv := obj.Signature().Recv(); recv != nil {
			if name == "Error" && len(call.Args) > 0 && errorValue(call.Args[0]) {
				return flow{Source: true}
			}
			path, t := namedType(recv.Type())
			if path == report.DispatchPrefix+"githubapp" && (t == "StatusError" || t == "RateLimitError") && name == "Message" {
				return flow{Source: true} // reads GitHub's message from Body
			}
		}
		switch {
		case pkg == "fmt" && (name == "Sprintf" || name == "Errorf" || name == "Sprint" || name == "Sprintln" || name == "Appendf"):
			var found flow
			for i, arg := range call.Args {
				if i == len(call.Args)-1 && (name == "Sprintf" || name == "Errorf" || name == "Appendf") && typeOnlyFormat(call.Args[i-1]) {
					continue
				}
				found = found.or(q.arg(arg))
			}
			return found
		case pkg == "strings" || pkg == "bytes" || pkg == "cmp" && name == "Or":
			if result < fn.Signature.Results().Len() && canCarryText(fn.Signature.Results().At(result).Type()) {
				return q.values(call.Args)
			}
		case pkg == "log/slog" && (name == "Any" || name == "String" || name == "Group"):
			var found flow
			for _, arg := range call.Args {
				found = found.or(q.arg(arg))
			}
			return found
		}
	}
	return q.apply(q.analysis.summary(fn, result), call.Args, call.Value)
}

func (a *analysisState) summary(fn *ssa.Function, result int) flow {
	results := a.returns[fn]
	if results == nil {
		if obj, ok := fn.Object().(*types.Func); ok && obj.Pkg() != nil && obj.Pkg() != a.pass.Pkg && report.InModule(obj.Pkg().Path()) {
			var known bool
			results, known = a.imports[obj]
			if !known {
				var fact errorTextFact
				if a.pass.ImportObjectFact(obj, &fact) {
					results = fact.Results
				}
				a.imports[obj] = results
			}
		}
	}
	if result < len(results) {
		return results[result]
	}
	return flow{}
}

func (q *trace) apply(summary flow, args []ssa.Value, callable ssa.Value) flow {
	found := flow{Source: summary.Source}
	for i, arg := range args {
		found = found.or(q.applyInput(summary, i, arg))
	}
	if closure, ok := callable.(*ssa.MakeClosure); ok {
		fn := closure.Fn.(*ssa.Function)
		for i, binding := range closure.Bindings {
			found = found.or(q.applyInput(summary, len(fn.Params)+i, binding))
		}
	}
	return found
}

func (q *trace) applyInput(summary flow, i int, value ssa.Value) flow {
	if summary.Formatted&(1<<i) != 0 {
		return q.arg(value)
	}
	if summary.Inputs&(1<<i) != 0 {
		return q.value(value)
	}
	return flow{}
}

// A type or pointer format does not invoke the operand's Error method.
func typeOnlyFormat(v ssa.Value) bool {
	c, ok := v.(*ssa.Const)
	if !ok || !isString(c.Type()) {
		return false
	}
	for s := constant.StringVal(c.Value); ; {
		_, after, ok := strings.Cut(s, "%")
		if !ok {
			return true
		}
		if len(after) == 0 || !strings.ContainsRune("%Tp", rune(after[0])) {
			return false
		}
		s = after[1:]
	}
}
