package contractsource

import (
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

// tracer proves every implementation that a tracer value can hold. A value met before adds none.
func (e *driverEffects) tracer(value ssa.Value) {
	if value == nil || e.values[value] {
		return
	}
	e.values[value] = true
	if _, iface := value.Type().Underlying().(*types.Interface); !iface {
		e.implementation(value)
		return
	}
	switch value := value.(type) {
	case *ssa.Const:
		return
	case *ssa.TypeAssert:
		e.tracer(value.X)
		return
	case *ssa.Extract:
		if assertion, ok := value.Tuple.(*ssa.TypeAssert); ok {
			e.tracer(assertion.X)
			return
		}
	case *ssa.UnOp:
		if value.Op != token.MUL {
			break
		}
		switch address := value.X.(type) {
		case *ssa.FieldAddr:
			if owner, name, known := fieldIdentity(address); known && driverRegistration(owner, name) {
				return
			}
			stores, known := e.p.stored(address)
			if !known {
				e.refuse("has a tracer field with unresolved writers", valuePlaces(value)...)
			}
			for _, store := range stores {
				e.tracer(store.Val)
			}
			return
		case *ssa.IndexAddr:
			e.members(address.X)
			return
		}
	}
	e.sources(value, e.tracer)
}

func (e *driverEffects) sources(value ssa.Value, follow func(ssa.Value)) {
	if parameter, ok := value.(*ssa.Parameter); ok && !e.p.application(parameter.Parent()) {
		if arguments, known := e.arguments(parameter); known {
			for _, argument := range arguments {
				follow(argument)
			}
			return
		}
	} else if sources, known := e.p.a.flow.sources(value); known && len(sources) != 0 {
		for _, source := range sources {
			follow(source)
		}
		return
	}
	e.refuse("has an unresolved tracer implementation", valuePlaces(value)...)
}

// arguments lists what application source passes to a driver function that builds a tracer. Code
// with no application source cannot return one to the application unresolved.
func (e *driverEffects) arguments(parameter *ssa.Parameter) ([]ssa.Value, bool) {
	fn := parameter.Parent()
	if !apiPackage(functionPackage(fn)) || e.p.a.flow.escaped[fn] {
		return nil, false
	}
	var arguments []ssa.Value
	for index, candidate := range fn.Params {
		if candidate != parameter {
			continue
		}
		for _, common := range e.p.a.flow.staticCalls[fn] {
			if index >= len(common.Args) {
				return nil, false
			}
			arguments = append(arguments, common.Args[index])
		}
	}
	return arguments, true
}

// members proves each tracer that source stores in an element of any slice of the same type, so
// that no alias of the slice can hide one, and that the slice itself comes from that source.
func (e *driverEffects) members(slice ssa.Value) {
	e.slice(slice)
	under, ok := slice.Type().Underlying().(*types.Slice)
	if !ok {
		e.refuse("has an unresolved tracer collection", valuePlaces(slice)...)
		return
	}
	for _, store := range e.p.members {
		if types.Identical(store.Val.Type(), under.Elem()) {
			e.tracer(store.Val)
		}
	}
	for _, spread := range e.p.spreads {
		if types.Identical(spread.Common().Args[0].Type().Underlying(), under) {
			e.slice(spread.Common().Args[1])
		}
	}
}

func (e *driverEffects) slice(value ssa.Value) {
	if e.values[value] {
		return
	}
	e.values[value] = true
	switch value := value.(type) {
	case *ssa.Const, *ssa.MakeSlice:
		return
	case *ssa.Slice:
		if _, array := value.X.(*ssa.Alloc); !array {
			e.slice(value.X)
		}
		return
	case *ssa.Call:
		if builtin, ok := value.Common().Value.(*ssa.Builtin); ok && builtin.Name() == "append" {
			for _, argument := range value.Common().Args {
				e.slice(argument)
			}
			return
		}
	case *ssa.UnOp:
		if address, ok := value.X.(*ssa.FieldAddr); ok && value.Op == token.MUL {
			stores, known := e.p.stored(address)
			if !known {
				e.refuse("has a tracer collection with unresolved writers", valuePlaces(value)...)
			}
			for _, store := range stores {
				e.slice(store.Val)
			}
			return
		}
	}
	e.sources(value, e.slice)
}

// implementation proves the driver's contracts on a concrete tracer type. Its elements and fields
// are proved for every object of the type, so the type is proved once.
func (e *driverEffects) implementation(value ssa.Value) {
	at := valuePlaces(value)
	if !e.constructed(value, map[ssa.Value]bool{}) {
		e.refuse("has a tracer that code outside the application builds: "+types.TypeString(value.Type(), nil), at...)
		return
	}
	for _, known := range e.tracers {
		if types.Identical(known, value.Type()) {
			return
		}
	}
	e.tracers = append(e.tracers, value.Type())
	if !e.p.a.driverSource("tracer.go", driverSources["tracer.go"]) || !e.p.a.driverSource("conn.go", driverSources["conn.go"]) {
		e.refuse("has an unresolved driver source boundary", at...)
		return
	}
	name, from := e.name, e.from
	defer func() { e.name, e.from = name, from }()
	e.from = append(at, from...)
	methods := types.NewMethodSet(value.Type())
	for _, contract := range driverContracts {
		pkg := e.p.a.program.SSA.ImportedPackage(contract.pkg)
		if pkg == nil {
			continue
		}
		if contract.pkg != driverPath && (!e.p.a.driverSource("pgxpool/pool.go", driverPoolSource) || !e.p.a.driverSource("pgxpool/tracer.go", driverPoolTracerSource)) {
			e.refuse("has an unresolved pool source boundary")
			continue
		}
		iface, ok := pkg.Pkg.Scope().Lookup(contract.name).Type().Underlying().(*types.Interface)
		if !ok || !types.Implements(value.Type(), iface) {
			continue
		}
		for index := range iface.NumMethods() {
			method, _ := methods.Lookup(nil, iface.Method(index).Name()).Obj().(*types.Func)
			e.name = method.FullName()
			e.callback(callable{function: e.p.a.program.SSA.FuncValue(method)}, e.name)
		}
	}
}

// constructed reports that application source builds the tracer, itself or through a driver
// function, so that the stores the proof follows are all that its fields can hold.
func (e *driverEffects) constructed(value ssa.Value, seen map[ssa.Value]bool) bool {
	pkg, _ := typeIdentity(value.Type())
	if e.p.a.flow.application[pkg] || seen[value] {
		return true
	}
	seen[value] = true
	switch value := value.(type) {
	case *ssa.Alloc, *ssa.Const:
		return true
	case *ssa.Call:
		if callee := value.Common().StaticCallee(); callee != nil && apiPackage(functionPackage(callee)) {
			return true
		}
	}
	sources, known := e.p.a.flow.sources(value)
	if !known || len(sources) == 0 {
		return false
	}
	for _, source := range sources {
		if !e.constructed(source, seen) {
			return false
		}
	}
	return true
}
