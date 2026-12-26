package contractsource

import (
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

// configurations proves that only the driver and application source create and change driver
// configuration. The driver leaves each callback at its default, so every callback a connection
// can run is then one that an application field store registers.
func (p *driverProof) configurations() {
	for _, fn := range p.functions {
		if !p.application(fn) {
			continue
		}
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				switch instruction := instruction.(type) {
				case *ssa.MakeInterface:
					if holdsConfiguration(instruction.X.Type()) {
						p.a.unresolved("a driver configuration is converted to an interface", valuePlaces(instruction)...)
					}
				case *ssa.TypeAssert:
					if holdsConfiguration(instruction.AssertedType) {
						p.a.unresolved("a driver configuration is taken from an interface", valuePlaces(instruction)...)
					}
				case *ssa.UnOp:
					if p.libraryMemory(instruction) && reachesConfiguration(instruction.Type(), map[types.Type]bool{}) {
						p.a.unresolved("a driver configuration comes from outside the application", valuePlaces(instruction)...)
					}
				case *ssa.Store:
					p.configurationStore(instruction)
				case *ssa.FieldAddr:
					p.registrationAddress(instruction)
				case ssa.CallInstruction:
					p.configurationCall(instruction)
				}
			}
		}
	}
}

func (p *driverProof) configurationStore(store *ssa.Store) {
	owner, name, known := storedField(store)
	replaced := known && owner == driverPath+"/pgxpool.Config" && name == "ConnConfig"
	if _, variable := store.Addr.(*ssa.Alloc); !variable {
		if named, ok := types.Unalias(store.Val.Type()).(*types.Named); ok {
			pkg, name := typeIdentity(named)
			replaced = replaced || driverConfiguration(pkg+"."+name)
		}
	}
	if replaced {
		p.a.unresolved("a whole driver configuration is replaced", store, store.Parent())
	}
}

func (p *driverProof) registrationAddress(address *ssa.FieldAddr) {
	owner, name, known := fieldIdentity(address)
	if !known || !driverRegistration(owner, name) {
		return
	}
	for _, reference := range *address.Referrers() {
		switch reference := reference.(type) {
		case *ssa.DebugRef, *ssa.UnOp:
			continue
		case *ssa.Store:
			if reference.Addr == address {
				continue
			}
		}
		p.a.unresolved("the address of a driver callback field escapes: "+name, reference, address, address.Parent())
	}
}

func (p *driverProof) configurationCall(call ssa.CallInstruction) {
	common := call.Common()
	if _, builtin := common.Value.(*ssa.Builtin); builtin {
		return
	}
	given := slices.ContainsFunc(common.Args, func(argument ssa.Value) bool { return holdsConfiguration(argument.Type()) })
	returned := false
	results := common.Signature().Results()
	for index := range results.Len() {
		returned = returned || reachesConfiguration(results.At(index).Type(), map[types.Type]bool{})
	}
	if !given && !returned {
		return
	}
	at := []positioned{call, call.Parent()}
	outside := given || p.library
	if common.IsInvoke() {
		if pkg, _ := typeIdentity(common.Value.Type()); apiPackage(pkg) {
			return
		}
		if outside {
			p.a.unresolved("a driver configuration passes through an unresolved implementation: "+common.Method.FullName(), at...)
			return
		}
		for _, fn := range p.functions {
			if fn.Signature.Recv() != nil && fn.Name() == common.Method.Name() && p.application(fn) && len(fn.Blocks) == 0 &&
				types.Identical(fn.Signature, common.Signature()) {
				p.a.unresolved("a driver configuration passes through an implementation with no body: "+fn.String(), append([]positioned{fn}, at...)...)
			}
		}
		return
	}
	targets, foreign, _ := p.dynamic(common)
	for _, target := range targets {
		fn := p.declared(target.function)
		resolved := fn != nil && (apiPackage(functionPackage(fn)) || !outside)
		if p.application(fn) {
			resolved = len(fn.Blocks) != 0
		}
		if resolved {
			continue
		}
		p.a.unresolved("a driver configuration passes through code with no application source: "+target.function.String(), target.places(at)...)
	}
	if !outside {
		return
	}
	for _, source := range foreign {
		p.a.unresolved("a driver configuration passes through a function from outside the application", append([]positioned{source, source.Parent()}, at...)...)
	}
}

func holdsConfiguration(typ types.Type) bool {
	for {
		pkg, name := typeIdentity(typ)
		if pkg != "" {
			return driverConfiguration(pkg + "." + name)
		}
		switch under := types.Unalias(typ).(type) {
		case *types.Pointer:
			typ = under.Elem()
		case *types.Slice:
			typ = under.Elem()
		case *types.Array:
			typ = under.Elem()
		case *types.Map:
			typ = under.Elem()
		case *types.Chan:
			typ = under.Elem()
		default:
			return false
		}
	}
}

// reachesConfiguration also follows the driver's own handles, whose connections run the
// callbacks of the configuration they were opened with.
func reachesConfiguration(typ types.Type, seen map[types.Type]bool) bool {
	if holdsConfiguration(typ) {
		return true
	}
	if seen[typ] {
		return false
	}
	seen[typ] = true
	switch typ := types.Unalias(typ).(type) {
	case *types.Named:
		if typ.Obj().Pkg() == nil || !apiPackage(typ.Obj().Pkg().Path()) {
			return false
		}
		structure, ok := typ.Underlying().(*types.Struct)
		if !ok {
			return false
		}
		for index := range structure.NumFields() {
			if reachesConfiguration(structure.Field(index).Type(), seen) {
				return true
			}
		}
	case *types.Pointer:
		return reachesConfiguration(typ.Elem(), seen)
	case *types.Slice:
		return reachesConfiguration(typ.Elem(), seen)
	}
	return false
}
