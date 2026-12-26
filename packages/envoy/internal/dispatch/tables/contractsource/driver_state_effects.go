package contractsource

import (
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

// driverEffects proves one registration: no callback it reaches runs SQL outside the execution
// inventory, or changes or gives away the statement, arguments, batch, handle or configuration
// that the driver passes to it.
type driverEffects struct {
	p        *driverProof
	name     string
	sessions []ssa.Value
	from     []positioned
	held     map[ssa.Value]bool
	bodies   map[*ssa.Function]bool
	values   map[ssa.Value]bool
	tracers  []types.Type
}

func newDriverEffects(p *driverProof, name string, sessions []ssa.Value, from []positioned) *driverEffects {
	return &driverEffects{p: p, name: name, sessions: sessions, from: from,
		held: map[ssa.Value]bool{}, bodies: map[*ssa.Function]bool{}, values: map[ssa.Value]bool{}}
}

func (e *driverEffects) refuse(reason string, at ...positioned) {
	e.p.a.unresolved("driver callback "+e.name+" "+reason, append(slices.Clone(at), e.from...)...)
}

func (e *driverEffects) callback(target callable, name string) {
	fn := e.p.declared(target.function)
	if fn == nil || len(fn.Blocks) == 0 || !e.p.application(fn) && !apiPackage(functionPackage(fn)) {
		if fn == nil {
			e.refuse("has no source: " + name)
			return
		}
		e.refuse("has no application or driver body: "+fn.String(), fn)
		return
	}
	for _, parameter := range fn.Params {
		pkg, typ := typeIdentity(parameter.Type())
		if pkg == driverPath && typ == "Conn" || pkg == driverPath+"/pgconn" && typ == "PgConn" {
			e.bind(parameter)
		}
	}
	e.body(fn)
	for _, block := range fn.Blocks {
		for _, instruction := range block.Instrs {
			if returned, ok := instruction.(*ssa.Return); ok && slices.ContainsFunc(returned.Results, e.holds) {
				e.refuse("returns driver state", returned, fn)
			}
		}
	}
}

// connections refuses an application network connection: the driver writes each statement
// through it.
func (e *driverEffects) connections() {
	for fn := range e.bodies {
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				boxed, ok := instruction.(*ssa.MakeInterface)
				if !ok {
					continue
				}
				if pkg, name := typeIdentity(boxed.Type()); pkg != "net" || name != "Conn" {
					continue
				}
				if pkg, _ := typeIdentity(boxed.X.Type()); e.p.a.flow.application[pkg] {
					e.refuse("puts an application connection under the driver: "+types.TypeString(boxed.X.Type(), nil), valuePlaces(boxed)...)
				}
			}
		}
	}
}

func (e *driverEffects) bind(parameter *ssa.Parameter) {
	bound, _ := e.p.a.flow.parameters(parameter)
	for _, session := range e.sessions {
		if session != parameter && !slices.Contains(bound, session) {
			bound = append(bound, session)
		}
	}
	if len(bound) != 0 {
		e.p.a.flow.bindings[parameter] = bound
	}
}

func (e *driverEffects) body(fn *ssa.Function) {
	if e.bodies[fn] {
		return
	}
	e.bodies[fn] = true
	for _, block := range fn.Blocks {
		for _, instruction := range block.Instrs {
			switch instruction := instruction.(type) {
			case *ssa.Store:
				e.store(instruction)
			case *ssa.MapUpdate:
				if e.holds(instruction.Map) && !e.p.ignoredByDriver(instruction.Map) {
					e.refuse("changes driver state", instruction, fn)
				}
				if e.holds(instruction.Key) || e.holds(instruction.Value) {
					e.refuse("keeps driver state after it returns", instruction, fn)
				}
			case *ssa.Send:
				if e.holds(instruction.X) {
					e.refuse("sends driver state to other code", instruction, fn)
				}
			case *ssa.Select:
				for _, state := range instruction.States {
					if state.Send != nil && e.holds(state.Send) {
						e.refuse("sends driver state to other code", instruction, fn)
					}
				}
			case *ssa.MakeClosure:
				if wrapper, ok := instruction.Fn.(*ssa.Function); ok {
					if method := e.p.declared(wrapper); method != nil && method != wrapper && e.p.application(method) {
						e.body(method)
					}
				}
			case ssa.CallInstruction:
				e.call(fn, instruction)
			}
		}
	}
	for _, anonymous := range fn.AnonFuncs {
		e.body(anonymous)
	}
}

func (e *driverEffects) store(store *ssa.Store) {
	if owner, name, known := storedField(store); known && driverConfiguration(owner) {
		if driverRegistration(owner, name) {
			return
		}
		if _, setting := store.Val.Type().Underlying().(*types.Basic); setting {
			return
		}
	}
	if e.driverMemory(store.Addr) {
		e.refuse("changes driver state", store, store.Parent())
		return
	}
	if _, variable := addressRoot(store.Addr).(*ssa.Alloc); !variable && e.holds(store.Val) {
		e.refuse("keeps driver state after it returns", store, store.Parent())
	}
}

func addressRoot(address ssa.Value) ssa.Value {
	for {
		switch inner := address.(type) {
		case *ssa.FieldAddr:
			address = inner.X
		case *ssa.IndexAddr:
			if _, slice := inner.X.Type().Underlying().(*types.Slice); slice {
				return inner.X
			}
			address = inner.X
		default:
			return address
		}
	}
}

// driverMemory reports an address in memory that the driver reads again: through a pointer to a
// driver structure, or an element of a slice the driver passed.
func (e *driverEffects) driverMemory(address ssa.Value) bool {
	root := addressRoot(address)
	switch root.(type) {
	case *ssa.Alloc, *ssa.Global, *ssa.FreeVar:
		return false
	}
	if _, slice := root.Type().Underlying().(*types.Slice); slice {
		return e.holds(root)
	}
	for current := address; current != root; {
		switch inner := current.(type) {
		case *ssa.FieldAddr:
			if pkg, _ := typeIdentity(inner.X.Type()); apiPackage(pkg) {
				return true
			}
			current = inner.X
		case *ssa.IndexAddr:
			current = inner.X
		}
	}
	if pkg, _ := typeIdentity(root.Type()); pkg != "" {
		return apiPackage(pkg)
	}
	return e.holds(root)
}

func (e *driverEffects) call(fn *ssa.Function, call ssa.CallInstruction) {
	common := call.Common()
	at := []positioned{call, fn}
	if builtin, ok := common.Value.(*ssa.Builtin); ok {
		switch builtin.Name() {
		case "append", "copy":
			if e.holds(common.Args[0]) {
				e.refuse("changes driver state with "+builtin.Name(), at...)
			}
		case "delete", "clear":
			if e.holds(common.Args[0]) && !e.p.ignoredByDriver(common.Args[0]) {
				e.refuse("changes driver state with "+builtin.Name(), at...)
			}
		}
		return
	}
	if len(e.p.a.executions(call)) != 0 {
		if !e.p.application(fn) {
			e.refuse("runs SQL outside the execution inventory in "+fn.String(), at...)
		}
		return
	}
	held := common.IsInvoke() && e.holds(common.Value) || slices.ContainsFunc(common.Args, e.holds)
	if common.IsInvoke() {
		switch pkg, _ := typeIdentity(common.Value.Type()); {
		case driverContract(common.Value.Type()):
			e.tracer(common.Value)
		case apiPackage(pkg):
		case held:
			e.refuse("gives driver state to an unresolved implementation: "+common.Method.FullName(), at...)
		}
		return
	}
	targets, foreign, resolved := e.p.dynamic(common)
	for _, target := range targets {
		if !resolved && !held && len(target.function.Blocks) != 0 {
			continue
		}
		e.enter(fn, target.callable, common.Args, held, target.places(at))
	}
	if held {
		for _, source := range foreign {
			e.refuse("gives driver state to a function from outside the application", append([]positioned{source, source.Parent()}, at...)...)
		}
	}
}

func (e *driverEffects) enter(caller *ssa.Function, target callable, arguments []ssa.Value, held bool, at []positioned) {
	fn := e.p.declared(target.function)
	switch {
	case fn == nil:
		e.refuse("calls a function with no source: "+target.function.String(), at...)
	case e.p.application(fn) && len(fn.Blocks) == 0:
		e.refuse("calls a function with no body: "+fn.String(), at...)
	case e.p.application(fn), apiPackage(functionPackage(fn)) && !e.p.application(caller):
		if fn != target.function {
			arguments = append(slices.Clone(target.bindings), arguments...)
		}
		for index, argument := range arguments {
			if index < len(fn.Params) && !e.held[fn.Params[index]] && e.holds(argument) {
				e.held[fn.Params[index]] = true
				delete(e.bodies, fn)
			}
		}
		e.body(fn)
	case apiPackage(functionPackage(fn)):
	case held:
		e.refuse("gives driver state to code outside the application: "+fn.String(), at...)
	}
}

// holds reports whether code that receives value could change or use what the driver passed to
// the callback.
func (e *driverEffects) holds(value ssa.Value) bool {
	return e.reaches(value, map[ssa.Value]bool{})
}

func (e *driverEffects) reaches(value ssa.Value, seen map[ssa.Value]bool) bool {
	if value == nil || seen[value] {
		return false
	}
	seen[value] = true
	if e.held[value] || driverStateType(value.Type(), map[types.Type]bool{}) {
		return true
	}
	from := func(values ...ssa.Value) bool {
		return slices.ContainsFunc(values, func(value ssa.Value) bool { return e.reaches(value, seen) })
	}
	switch value := value.(type) {
	case *ssa.MakeInterface:
		return from(value.X)
	case *ssa.ChangeInterface:
		return from(value.X)
	case *ssa.ChangeType:
		return from(value.X)
	case *ssa.Slice:
		return from(value.X)
	case *ssa.Phi:
		return from(value.Edges...)
	case *ssa.FreeVar:
		return from(e.p.a.flow.captures(value)...)
	case *ssa.Alloc:
		return e.contains(value, seen)
	case *ssa.MakeClosure:
		wrapper, ok := value.Fn.(*ssa.Function)
		return ok && e.p.declared(wrapper) != wrapper && from(value.Bindings...)
	}
	if !sharesMemory(value.Type()) {
		return false
	}
	switch value := value.(type) {
	case *ssa.TypeAssert:
		return from(value.X)
	case *ssa.Extract:
		return from(value.Tuple)
	case *ssa.UnOp:
		return from(value.X)
	case *ssa.FieldAddr:
		return from(value.X)
	case *ssa.Field:
		return from(value.X)
	case *ssa.IndexAddr:
		return from(value.X)
	case *ssa.Index:
		return from(value.X)
	case *ssa.Lookup:
		return from(value.X)
	case *ssa.Next:
		return from(value.Iter)
	case *ssa.Range:
		return from(value.X)
	case *ssa.Call:
		return value.Common().IsInvoke() && from(value.Common().Value) || from(value.Common().Args...)
	}
	return false
}

func (e *driverEffects) contains(address ssa.Value, seen map[ssa.Value]bool) bool {
	for _, reference := range *address.Referrers() {
		switch reference := reference.(type) {
		case *ssa.Store:
			if reference.Addr == address && e.reaches(reference.Val, seen) {
				return true
			}
		case *ssa.FieldAddr:
			if e.contains(reference, seen) {
				return true
			}
		case *ssa.IndexAddr:
			if e.contains(reference, seen) {
				return true
			}
		}
	}
	return false
}

// sharesMemory excludes what a holder cannot use to change its origin: plain values, an error,
// and the context, which the driver passes on without reading SQL from it.
func sharesMemory(typ types.Type) bool {
	if pkg, name := typeIdentity(typ); pkg == "context" && name == "Context" || types.Identical(typ, types.Universe.Lookup("error").Type()) {
		return false
	}
	switch under := typ.Underlying().(type) {
	case *types.Pointer, *types.Slice, *types.Map, *types.Chan, *types.Interface:
		return true
	case *types.Tuple:
		return true
	case *types.Basic:
		return under.Kind() == types.Invalid || under.Kind() == types.UnsafePointer
	}
	return false
}

// driverStateType reports a type through which code can reach memory of the driver. A driver
// structure of plain fields alone, such as a command tag or a server error, is a copy.
func driverStateType(typ types.Type, seen map[types.Type]bool) bool {
	typ = types.Unalias(typ)
	if seen[typ] {
		return false
	}
	seen[typ] = true
	switch typ := typ.(type) {
	case *types.Named:
		if typ.Obj().Pkg() != nil && apiPackage(typ.Obj().Pkg().Path()) {
			return !plainType(typ.Underlying(), map[types.Type]bool{})
		}
		return driverStateType(typ.Underlying(), seen)
	case *types.Pointer:
		return driverStateType(typ.Elem(), seen)
	case *types.Slice:
		return driverStateType(typ.Elem(), seen)
	case *types.Array:
		return driverStateType(typ.Elem(), seen)
	case *types.Chan:
		return driverStateType(typ.Elem(), seen)
	case *types.Map:
		return driverStateType(typ.Key(), seen) || driverStateType(typ.Elem(), seen)
	case *types.Struct:
		for index := range typ.NumFields() {
			if driverStateType(typ.Field(index).Type(), seen) {
				return true
			}
		}
	}
	return false
}

func plainType(typ types.Type, seen map[types.Type]bool) bool {
	if seen[typ] {
		return true
	}
	seen[typ] = true
	switch typ := typ.Underlying().(type) {
	case *types.Basic:
		return typ.Kind() != types.UnsafePointer
	case *types.Array:
		return plainType(typ.Elem(), seen)
	case *types.Struct:
		for index := range typ.NumFields() {
			if !plainType(typ.Field(index).Type(), seen) {
				return false
			}
		}
		return true
	}
	return false
}

// ignoredByDriver proves that a map belongs to the application: a driver accessor returns it, and
// no driver function reads or changes an entry of the field that holds it.
func (p *driverProof) ignoredByDriver(value ssa.Value) bool {
	call, ok := value.(*ssa.Call)
	if !ok {
		return false
	}
	accessor := call.Common().StaticCallee()
	if accessor == nil || !apiPackage(functionPackage(accessor)) {
		return false
	}
	found := false
	for _, block := range accessor.Blocks {
		for _, instruction := range block.Instrs {
			returned, ok := instruction.(*ssa.Return)
			if !ok {
				continue
			}
			if len(returned.Results) != 1 {
				return false
			}
			load, ok := returned.Results[0].(*ssa.UnOp)
			if !ok || load.Op != token.MUL {
				return false
			}
			field, ok := load.X.(*ssa.FieldAddr)
			if !ok {
				return false
			}
			key, known := addressedField(field)
			if !known || !p.fieldIgnored(key) {
				return false
			}
			found = true
		}
	}
	return found
}

func (p *driverProof) fieldIgnored(key fieldKey) bool {
	if ignored, known := p.ignored[key]; known {
		return ignored
	}
	p.ignored[key] = !p.copied[key]
	if p.copied[key] {
		return false
	}
	for _, field := range p.fields[key] {
		if p.application(field.Parent()) {
			continue
		}
		for _, reference := range *field.Referrers() {
			switch reference := reference.(type) {
			case *ssa.DebugRef:
				continue
			case *ssa.Store:
				if reference.Addr == field {
					continue
				}
			case *ssa.UnOp:
				if p.valueIgnored(reference) {
					continue
				}
			}
			p.ignored[key] = false
			return false
		}
	}
	return true
}

func (p *driverProof) valueIgnored(value ssa.Value) bool {
	for _, reference := range *value.Referrers() {
		switch reference := reference.(type) {
		case *ssa.DebugRef:
			continue
		case *ssa.Return:
			if !p.called[value.Parent()] {
				continue
			}
		case *ssa.Store:
			if field, ok := reference.Addr.(*ssa.FieldAddr); ok && reference.Val == value {
				if key, known := addressedField(field); known && p.fieldIgnored(key) {
					continue
				}
			}
		}
		return false
	}
	return true
}
