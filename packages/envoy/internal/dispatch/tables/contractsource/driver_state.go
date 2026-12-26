package contractsource

import (
	"fmt"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"

	"golang.org/x/tools/go/ssa"
)

const driverPoolSource = "cee6d936a554300069ec798349e936f91bd89c34d8167dc8f2e209b3076bce3b"
const driverPoolTracerSource = "3dc5541464d726d2c8baa9271782b5888a3d9706d5de30b153d2e78907183c58"

var driverContracts = []struct{ pkg, name string }{
	{driverPath, "QueryTracer"},
	{driverPath, "BatchTracer"},
	{driverPath, "CopyFromTracer"},
	{driverPath, "PrepareTracer"},
	{driverPath, "ConnectTracer"},
	{driverPath + "/pgxpool", "AcquireTracer"},
	{driverPath + "/pgxpool", "ReleaseTracer"},
}

type positioned interface{ Pos() token.Pos }

// unresolved records a reason that the whole summary is incomplete, at the first node that the
// selected source tree holds.
func (a *analyzer) unresolved(reason string, nodes ...positioned) {
	a.manifest.Unknown = append(a.manifest.Unknown, a.place(nodes)+": "+reason)
}

func (a *analyzer) place(nodes []positioned) string {
	for _, node := range nodes {
		if !node.Pos().IsValid() {
			continue
		}
		position := a.program.SSA.Fset.PositionFor(node.Pos(), false)
		name, err := filepath.Rel(a.program.Root, position.Filename)
		if err == nil && filepath.IsLocal(name) {
			return fmt.Sprintf("%s:%d", filepath.ToSlash(name), position.Line)
		}
	}
	return "position unknown"
}

// valuePlaces lists the source constructs nearest to a value: itself, what consumes it, and the
// function that holds it.
func valuePlaces(value ssa.Value) []positioned {
	nodes := []positioned{value}
	if boxed, ok := value.(*ssa.MakeInterface); ok {
		nodes = append(nodes, boxed.X)
	}
	if refs := value.Referrers(); refs != nil {
		for _, reference := range *refs {
			nodes = append(nodes, reference)
		}
	}
	if parent := value.Parent(); parent != nil {
		nodes = append(nodes, parent)
	}
	return nodes
}

func (a *analyzer) driverState(functions []*ssa.Function) {
	p := newDriverProof(a, functions)
	p.configurations()
	for _, store := range a.flow.stores {
		owner, name, known := storedField(store)
		if !known || !driverRegistration(owner, name) || !a.operational[functionPackage(store.Parent())] {
			continue
		}
		if literal, ok := store.Val.(*ssa.Const); ok && literal.IsNil() {
			continue
		}
		at := []positioned{store, store.Parent()}
		if a.boundary != "" {
			a.unresolved(a.boundary, at...)
		}
		if owner == driverPath+"/pgxpool.Config" && !a.driverSource("pgxpool/pool.go", driverPoolSource) {
			a.unresolved("registered pool callback source boundary is unresolved", at...)
		}
		base, _, _ := a.field(store.Addr.(*ssa.FieldAddr))
		effects := newDriverEffects(p, name, a.sessions(base), at)
		if name == "Tracer" {
			effects.tracer(store.Val)
			continue
		}
		targets, known := a.flow.callees(store.Val, map[ssa.Value]bool{})
		if name == "BuildFrontend" {
			if known && len(targets) == 1 && a.boundary == "" {
				obj, _ := targets[0].function.Object().(*types.Func)
				if id := functionIdentity(obj); id.Package == driverPath+"/pgproto3" && id.Name == "NewFrontend" {
					continue
				}
			}
			a.unresolved("a custom protocol frontend can change SQL", at...)
			continue
		}
		if !known || len(targets) == 0 {
			a.unresolved("a registered connection callback is unresolved: "+name, at...)
			continue
		}
		for _, target := range targets {
			if name == "DialFunc" && target.function != nil && !p.application(p.declared(target.function)) {
				continue
			}
			effects.callback(target, name)
		}
		if name == "DialFunc" || name == "AfterNetConnect" {
			effects.connections()
		}
	}
}

func (a *analyzer) driverSource(file, digest string) bool {
	return a.program.SourceFiles["module/"+driverPath+"@"+driverVersion+"/"+file] == digest
}

func driverConfiguration(owner string) bool {
	return owner == driverPath+".ConnConfig" || owner == driverPath+"/pgconn.Config" || owner == driverPath+"/pgxpool.Config"
}

func driverRegistration(owner, name string) bool {
	switch owner {
	case driverPath + ".ConnConfig":
		return name == "Tracer"
	case driverPath + "/pgxpool.Config":
		switch name {
		case "AfterConnect", "BeforeConnect", "PrepareConn", "BeforeAcquire", "AfterRelease", "BeforeClose", "ShouldPing":
			return true
		}
	case driverPath + "/pgconn.Config":
		switch name {
		case "AfterConnect", "ValidateConnect", "AfterNetConnect", "DialFunc", "OnNotice", "OnNotification", "OnPgError", "BuildContextWatcherHandler", "BuildFrontend":
			return true
		}
	}
	return false
}

func driverContract(typ types.Type) bool {
	pkg, name := typeIdentity(typ)
	return slices.ContainsFunc(driverContracts, func(contract struct{ pkg, name string }) bool {
		return contract.pkg == pkg && contract.name == name
	})
}

func functionPackage(fn *ssa.Function) string {
	for fn != nil {
		if origin := fn.Origin(); origin != nil {
			fn = origin
		}
		if fn.Pkg != nil {
			return fn.Pkg.Pkg.Path()
		}
		if fn.Parent() == nil && fn.Object() != nil && fn.Object().Pkg() != nil {
			return fn.Object().Pkg().Path()
		}
		fn = fn.Parent()
	}
	return ""
}

type fieldKey struct {
	owner *types.TypeName
	index int
}

type foreignFunction struct {
	signature types.Type
	at        ssa.Instruction
}

// functionUse is a function that a call can reach, with the place that takes it as a value when
// the call does not name it.
type functionUse struct {
	callable
	taken ssa.Instruction
}

func (u functionUse) places(call []positioned) []positioned {
	if u.taken == nil {
		return call
	}
	return append([]positioned{u.taken, u.taken.Parent()}, call...)
}

// driverProof indexes what the application and the driver can store in driver configuration and
// in tracer values, so that a callback's effects follow from source rather than from its name.
type driverProof struct {
	a         *analyzer
	functions []*ssa.Function
	fields    map[fieldKey][]*ssa.FieldAddr
	copied    map[fieldKey]bool
	foreign   []foreignFunction
	members   []*ssa.Store
	spreads   []*ssa.Call
	ignored   map[fieldKey]bool
	called    map[*ssa.Function]bool
	// library is set where a package outside the application imports the driver. With none, code
	// outside the application cannot name a driver type, so a handle it returns is one that the
	// application gave it.
	library bool
}

func newDriverProof(a *analyzer, functions []*ssa.Function) *driverProof {
	p := &driverProof{a: a, fields: map[fieldKey][]*ssa.FieldAddr{}, copied: map[fieldKey]bool{},
		ignored: map[fieldKey]bool{}, called: map[*ssa.Function]bool{}}
	for _, pkg := range a.program.SSA.AllPackages() {
		if path := pkg.Pkg.Path(); !a.flow.application[path] && !apiPackage(path) {
			p.library = p.library || slices.ContainsFunc(pkg.Pkg.Imports(), func(imported *types.Package) bool { return apiPackage(imported.Path()) })
		}
	}
	for _, fn := range functions {
		application := p.application(fn)
		if !application && !apiPackage(functionPackage(fn)) {
			continue
		}
		p.functions = append(p.functions, fn)
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				p.index(instruction, application)
			}
		}
	}
	return p
}

func (p *driverProof) application(fn *ssa.Function) bool {
	return p.a.flow.application[functionPackage(fn)]
}

func (p *driverProof) index(instruction ssa.Instruction, application bool) {
	if application {
		p.imports(instruction)
	}
	switch instruction := instruction.(type) {
	case *ssa.FieldAddr:
		if key, known := addressedField(instruction); known {
			p.fields[key] = append(p.fields[key], instruction)
		}
	case *ssa.Field:
		if key, known := structField(instruction.X.Type(), instruction.Field); known && !application {
			p.copied[key] = true
		}
	case *ssa.Store:
		if driverContract(instruction.Val.Type()) {
			switch instruction.Addr.(type) {
			case *ssa.Alloc, *ssa.FreeVar, *ssa.Global, *ssa.FieldAddr:
			default:
				p.members = append(p.members, instruction)
			}
		}
	case *ssa.Call:
		if builtin, ok := instruction.Common().Value.(*ssa.Builtin); ok {
			if name := builtin.Name(); (name == "append" || name == "copy") && len(instruction.Common().Args) == 2 {
				if slice, ok := instruction.Common().Args[0].Type().Underlying().(*types.Slice); ok && driverContract(slice.Elem()) {
					p.spreads = append(p.spreads, instruction)
				}
			}
			return
		}
		if target := instruction.Common().StaticCallee(); target != nil && !application {
			p.called[target] = true
		}
	}
}

func (p *driverProof) imports(instruction ssa.Instruction) {
	switch instruction := instruction.(type) {
	case *ssa.Call:
		if _, builtin := instruction.Common().Value.(*ssa.Builtin); builtin {
			return
		}
		if target := instruction.Common().StaticCallee(); target == nil || !p.application(target) {
			p.foreignResult(instruction.Type(), instruction)
		}
	case *ssa.TypeAssert:
		p.foreignResult(instruction.AssertedType, instruction)
	case *ssa.UnOp:
		if p.libraryMemory(instruction) {
			p.foreignResult(instruction.Type(), instruction)
		}
	}
}

// libraryMemory reports a load from a variable or structure that neither the application nor the
// driver declares.
func (p *driverProof) libraryMemory(load *ssa.UnOp) bool {
	if load.Op != token.MUL {
		return false
	}
	var pkg string
	switch address := load.X.(type) {
	case *ssa.Global:
		pkg = address.Pkg.Pkg.Path()
	case *ssa.FieldAddr:
		pkg, _ = typeIdentity(address.X.Type())
	}
	return pkg != "" && !p.a.flow.application[pkg] && !apiPackage(pkg)
}

func (p *driverProof) foreignResult(typ types.Type, at ssa.Instruction) {
	switch under := typ.Underlying().(type) {
	case *types.Signature:
		p.foreign = append(p.foreign, foreignFunction{signature: under, at: at})
	case *types.Slice:
		p.foreignResult(under.Elem(), at)
	case *types.Map:
		p.foreignResult(under.Elem(), at)
	case *types.Pointer:
		if _, function := under.Elem().Underlying().(*types.Signature); function {
			p.foreignResult(under.Elem(), at)
		}
	}
	if tuple, ok := typ.(*types.Tuple); ok {
		for index := range tuple.Len() {
			p.foreignResult(tuple.At(index).Type(), at)
		}
	}
}

func structField(owner types.Type, index int) (fieldKey, bool) {
	named, ok := types.Unalias(owner).(*types.Named)
	if !ok {
		return fieldKey{}, false
	}
	return fieldKey{owner: named.Origin().Obj(), index: index}, true
}

func addressedField(address *ssa.FieldAddr) (fieldKey, bool) {
	pointer, ok := address.X.Type().Underlying().(*types.Pointer)
	if !ok {
		return fieldKey{}, false
	}
	return structField(pointer.Elem(), address.Field)
}

// stored lists every value that source stores in a struct field, or reports that the field's
// address is used in a way that can store another.
func (p *driverProof) stored(address *ssa.FieldAddr) ([]*ssa.Store, bool) {
	key, known := addressedField(address)
	if !known {
		return nil, false
	}
	var stores []*ssa.Store
	for _, field := range p.fields[key] {
		for _, reference := range *field.Referrers() {
			switch reference := reference.(type) {
			case *ssa.DebugRef, *ssa.UnOp:
			case *ssa.Store:
				if reference.Addr != field {
					return nil, false
				}
				stores = append(stores, reference)
			default:
				return nil, false
			}
		}
	}
	return stores, true
}

// dynamic lists the functions a call can reach. For an unresolved function value these are the
// functions of its signature that source takes as a value, with the places that bring in one
// from outside the application.
func (p *driverProof) dynamic(common *ssa.CallCommon) (targets []functionUse, foreign []ssa.Instruction, resolved bool) {
	if callees, known := p.a.flow.callees(common.Value, map[ssa.Value]bool{}); known {
		for _, callee := range callees {
			targets = append(targets, functionUse{callable: callee})
		}
		return targets, nil, true
	}
	for fn, uses := range p.a.flow.functionUses {
		if types.Identical(fn.Signature, common.Signature()) {
			targets = append(targets, functionUse{callable: callable{function: fn}, taken: uses[0]})
		}
	}
	for fn, closures := range p.a.flow.closures {
		if !types.Identical(fn.Signature, common.Signature()) {
			continue
		}
		for _, closure := range closures {
			targets = append(targets, functionUse{callable: callable{function: fn, bindings: closure.Bindings}, taken: closure})
		}
	}
	for _, function := range p.foreign {
		if types.Identical(function.signature, common.Signature()) {
			foreign = append(foreign, function.at)
		}
	}
	return targets, foreign, false
}

// declared returns the source function behind a compiler wrapper of a method value.
func (p *driverProof) declared(fn *ssa.Function) *ssa.Function {
	if fn != nil && fn.Syntax() == nil && len(fn.Blocks) != 0 {
		if method, ok := fn.Object().(*types.Func); ok && method.Signature().Recv() != nil {
			return p.a.program.SSA.FuncValue(method)
		}
	}
	return fn
}
