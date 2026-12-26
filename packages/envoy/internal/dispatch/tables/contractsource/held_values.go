package contractsource

import (
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// usedOnly reports that only the application holds a value, wherever it passes it, and that each
// other use is a call that the caller of usedOnly allows. A call can give the value on again.
func (flow *valueFlow) usedOnly(value ssa.Value, allows func(*ssa.Call) (allowed, again bool)) bool {
	seen := map[ssa.Value]bool{}
	var only func(ssa.Value) bool
	only = func(value ssa.Value) bool {
		if seen[value] {
			return true
		}
		seen[value] = true
		return value.Referrers() != nil && !slices.ContainsFunc(*value.Referrers(), func(use ssa.Instruction) bool {
			switch use := use.(type) {
			case *ssa.DebugRef, *ssa.BinOp, *ssa.If:
				return false
			case *ssa.Phi, *ssa.UnOp, *ssa.Extract, *ssa.ChangeInterface, *ssa.TypeAssert:
				return !only(use.(ssa.Value))
			case *ssa.Store:
				address, local := use.Addr.(*ssa.Alloc)
				return !local || use.Val != value || !only(address)
			case *ssa.Return:
				fn := use.Parent()
				if flow.escaped[fn] || fn.Parent() != nil || flow.invoked(fn) || len(use.Results) != 1 {
					return true
				}
				return slices.ContainsFunc(flow.calls, func(instruction ssa.CallInstruction) bool {
					call, ok := instruction.(*ssa.Call)
					return instruction.Common().StaticCallee() == fn && (!ok || !only(call))
				})
			case *ssa.Call:
				target := use.Common().StaticCallee()
				if target != nil && flow.isApplication(target) && len(target.Blocks) != 0 {
					for index, argument := range use.Common().Args {
						if argument == value && !only(target.Params[index]) {
							return true
						}
					}
					return false
				}
				allowed, again := allows(use)
				return !allowed || again && !only(use)
			}
			return true
		})
	}
	return only(value)
}

// onlyMeasured reports a call of reflect.ValueOf whose result, and each part of it, is only read.
func (flow *valueFlow) onlyMeasured(call *ssa.Call) bool {
	return flow.usedOnly(call, func(use *ssa.Call) (bool, bool) {
		target := use.Common().StaticCallee()
		if target == nil {
			return false, false
		}
		id := libraryIdentity(target)
		pkg, name := typeIdentity(use.Type())
		return id.Package == "reflect" && strings.HasSuffix(id.Receiver, "Value") && slices.Contains(reflectReads, id.Name), pkg == "reflect" && name == "Value"
	})
}

// reflectReads are the methods of reflect.Value that change nothing and that give the value or its
// parts only as another reflect.Value.
var reflectReads = strings.Fields(`Bool Bytes CanAddr CanInterface CanSet Cap Comparable Elem Equal Field FieldByName Float Index Int IsNil IsValid IsZero
	Kind Len MapIndex NumField NumMethod Pointer String Type Uint`)

// onlyClosed reports a network connection that is only closed.
func (flow *valueFlow) onlyClosed(call *ssa.Call) bool {
	return flow.usedOnly(call, func(use *ssa.Call) (bool, bool) {
		common := use.Common()
		return common.IsInvoke() && (common.Method.Name() == "Close" || common.Method.Name() == "NetConn"), common.IsInvoke() && common.Method.Name() == "NetConn"
	})
}
