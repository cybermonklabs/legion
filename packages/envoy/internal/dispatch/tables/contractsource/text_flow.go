package contractsource

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"
)

// textNode is one place that text can be in: a value, the elements or keys of containers that can
// share storage, a struct field, or what a builder has collected. A node that is not mixed holds
// only what one call of its home function puts there. Storage holds the zero value until something
// writes to it, where a parameter or a result that nothing gives has no value to read. An exposed
// node is one that code outside the application can fill, with all that it leads to. The elements of
// a container are sparse where one of them can still hold the zero value that it was made with.
//
// The slots of a function value are its parameters, from 0, and its results, from ^0 down. Only the
// calls and the functions that one value can join meet in them. A container is made where some
// value of it is not only a copy that a parameter, a load or a call gives, and only a container
// that is made keeps its content. An ungiven node names a parameter that no call gives a value. What
// an interface holds stays apart from its other values, and joins only what takes it back out.
type textNode struct {
	parent    *textNode
	elem, key *textNode
	slots     map[int]*textNode
	made      bool
	kept      bool
	ungiven   string
	answered  bool
	from      []ssa.Value
	formats   []*ssa.Call
	links     []*textNode
	scans     []scannedColumn
	splits    []textSplit
	outside   string
	types     []types.Type
	home      *ssa.Function
	mixed     bool
	storage   bool
	sparse    bool
	exposed   string
	asserted  []assertion
}

// assertion is a value that code takes out of an interface as one type that can share storage.
type assertion struct {
	typ   types.Type
	value ssa.Value
}

type textField struct {
	owner *textNode
	index int
}

type textSlot struct {
	name      string
	signature *textNode
	index     int
}

// openNode is storage that code outside the application holds.
type openNode struct {
	node *textNode
	// typ is the type by which the code holds the storage. An interface holds only what has its methods.
	typ    types.Type
	reason string
	// reads marks a holder that gives values and writes nothing to what they name.
	reads bool
	// driver marks a holder that knows the driver, and so can call what runs a statement.
	driver bool
}

type outsideType struct {
	typ    types.Type
	reason string
	driver bool
}

// textFlow is one pass over the application. It groups the containers that can share storage and
// keeps the direction of text between them, without regard to branches.
type textFlow struct {
	flow                           *valueFlow
	judged                         func(ssa.Value) bool
	catalogName, catalogDefinition func(scannedColumn) bool
	// splitting holds the calls whose text is being read, so one that cuts its own result ends.
	splitting   map[*ssa.Call]bool
	values      map[ssa.Value]*textNode
	results     map[*ssa.Call]map[int]*textNode
	structs     typeutil.Map
	fields      map[textField]*textNode
	signatures  typeutil.Map
	parameters  map[textSlot]*textNode
	returned    map[textSlot]*textNode
	application []*ssa.Function
	// containers names each method that the application declares on a type whose values share
	// storage but have no fields, and outsideMethods the methods that other modules can call
	// through an interface.
	containers     map[string]bool
	outsideMethods map[string][]outsideMethod
	// drivers names the packages of other modules that use the driver.
	drivers    map[string]bool
	open       []openNode
	outside    []outsideType
	unanswered []unansweredCall
	read       map[valueKey]readText
	frames     map[frameKey]*textFrame
	live       map[*textFrame]liveEdges
	reads      map[ssa.Value]bool
	wrapped    map[*ssa.Function]bool
	copies     []listCopy
	asserting  []*textNode
	// forwarded says for each name of a query whether all its rows are the driver's.
	forwarded map[string]bool
	// boxes lists the functions that an interface gets, by type.
	boxes typeutil.Map
	// generic names the functions with type parameters of which some call is known.
	generic map[*ssa.Function]bool
	// dead names the functions that nothing in a complete program runs.
	dead map[*ssa.Function]bool
}

// readText is what one value can hold, kept because many executions share a statement's builder.
type readText struct {
	composed Composition
	unknown  []string
}

// unansweredCall is a call through a value that gives storage or a struct. Where no function is
// known for a value that a caller must give, the call can give anything. A value that nothing sets
// is nil, and a call of it gives nothing.
type unansweredCall struct {
	target, result *textNode
	typ            types.Type
}

func (node *textNode) find() *textNode {
	for node.parent != nil {
		if node.parent.parent != nil {
			node.parent = node.parent.parent
		}
		node = node.parent
	}
	return node
}

func (node *textNode) element() *textNode {
	node = node.find()
	if node.elem == nil {
		node.elem = &textNode{home: node.home, mixed: node.mixed, storage: true, made: true, outside: node.exposed, exposed: node.exposed, kept: node.made}
	}
	return node.elem.find()
}

func (node *textNode) keys() *textNode {
	node = node.find()
	if node.key == nil {
		node.key = &textNode{home: node.home, mixed: node.mixed, storage: true, made: true, outside: node.exposed, exposed: node.exposed, kept: node.made}
	}
	return node.key.find()
}

// slot is a parameter or a result of the functions that a value can be.
func (node *textNode) slot(index int) *textNode {
	node = node.find()
	if node.slots == nil {
		node.slots = map[int]*textNode{}
	}
	if node.slots[index] == nil {
		slot := &textNode{mixed: true, exposed: node.exposed}
		if index >= 0 {
			slot.outside = node.exposed
		} else {
			slot.outside = node.outside
		}
		node.slots[index] = slot
	}
	return node.slots[index].find()
}

func (node *textNode) empty() bool {
	return len(node.from) == 0 && len(node.links) == 0 && len(node.formats) == 0 && len(node.scans) == 0 && len(node.splits) == 0 && node.outside == ""
}

func (node *textNode) refuse(reason string) {
	if node = node.find(); node.outside == "" {
		node.outside = reason
	}
}

func (node *textNode) size() int {
	return len(node.from) + len(node.formats) + len(node.links) + len(node.types) + len(node.scans) + len(node.splits)
}

func unify(left, right *textNode) {
	left, right = left.find(), right.find()
	if left == right {
		return
	}
	if left.size() < right.size() {
		left, right = right, left
	}
	right.parent = left
	left.mixed = left.mixed || right.mixed || left.home != right.home
	left.storage, left.sparse = left.storage || right.storage, left.sparse || right.sparse
	left.made, left.kept, left.answered = left.made || right.made, left.kept || right.kept, left.answered || right.answered
	if left.exposed == "" {
		left.exposed = right.exposed
	}
	if left.ungiven == "" {
		left.ungiven = right.ungiven
	}
	left.from = append(left.from, right.from...)
	left.formats = append(left.formats, right.formats...)
	left.links = append(left.links, right.links...)
	left.scans = append(left.scans, right.scans...)
	left.splits = append(left.splits, right.splits...)
	left.types = append(left.types, right.types...)
	left.asserted = append(left.asserted, right.asserted...)
	if left.outside == "" {
		left.outside = right.outside
	}
	elem, key, slots := right.elem, right.key, right.slots
	right.from, right.formats, right.links, right.scans, right.splits, right.types, right.elem, right.key, right.slots, right.asserted = nil, nil, nil, nil, nil, nil, nil, nil, nil, nil
	if left.elem == nil {
		left.elem = elem
	} else if elem != nil {
		unify(left.elem, elem)
	}
	left = left.find()
	if left.key == nil {
		left.key = key
	} else if key != nil {
		unify(left.key, key)
	}
	for index, slot := range slots {
		if left = left.find(); left.slots == nil {
			left.slots = map[int]*textNode{}
		}
		if left.slots[index] == nil {
			left.slots[index] = slot
		} else {
			unify(left.slots[index], slot)
		}
	}
}

func textType(typ types.Type) bool {
	basic, ok := typ.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

// sharedType reports a type whose values can name the same storage. An array counts as its elements.
func sharedType(typ types.Type) bool {
	switch typ.Underlying().(type) {
	case *types.Pointer, *types.Slice, *types.Map, *types.Chan, *types.Interface, *types.Signature, *types.Array:
		return true
	}
	return false
}

func (t *textFlow) node(value ssa.Value) *textNode {
	node := t.values[value]
	if node == nil {
		node = &textNode{home: value.Parent(), mixed: value.Parent() == nil, made: makes(value)}
		t.values[value] = node
		if fn, ok := value.(*ssa.Function); ok {
			node.home, node.mixed = nil, true
			node.types = append(node.types, value.Type())
			t.values[value] = node
			t.define(fn, node)
			return node.find()
		}
		if global, ok := value.(*ssa.Global); ok && !t.flow.application[global.Pkg.Pkg.Path()] {
			t.open = append(t.open, openNode{node, value.Type(), "a variable of " + global.Pkg.Pkg.Path(), !t.flow.escapedAddr[global] && len(t.flow.writes(global)) == 0, t.drivers[global.Pkg.Pkg.Path()]})
		}
		if sharedType(value.Type()) {
			node.types = append(node.types, value.Type())
		}
		if address, ok := value.(*ssa.FieldAddr); ok {
			unify(node.element(), t.field(address.X.Type().Underlying().(*types.Pointer).Elem(), address.Field))
		}
	}
	return node.find()
}

// makes reports whether the value is more than a copy of what another value holds.
func makes(value ssa.Value) bool {
	switch value := value.(type) {
	case *ssa.Parameter, *ssa.FreeVar, *ssa.Phi, *ssa.Extract, *ssa.Field, *ssa.Lookup, *ssa.Index, *ssa.TypeAssert, *ssa.ChangeType, *ssa.ChangeInterface, *ssa.Slice:
		return false
	case *ssa.UnOp:
		return value.Op != token.MUL
	case *ssa.Call:
		_, builtin := value.Common().Value.(*ssa.Builtin)
		return builtin
	}
	return true
}

// define joins the parameters and results of a function that is used as a value to the slots of
// that value. The value of a method is a wrapper around it, and the value of an interface's method
// can be any method of that name.
func (t *textFlow) define(fn *ssa.Function, node *textNode) {
	if t.flow.isApplication(fn) && fn.Synthetic == "" || fn.Object() == nil {
		t.join(fn, node, 0)
		return
	}
	object, ok := fn.Object().(*types.Func)
	if !ok || fn.Synthetic == "" {
		return
	}
	method := t.flow.program.SSA.FuncValue(object)
	first := 0
	if object.Signature().Recv() != nil && !strings.HasSuffix(fn.Name(), "$thunk") {
		first = 1
	}
	for _, target := range t.application {
		t.wrapped[target] = t.wrapped[target] || target == method
		if target != method && (method != nil || target.Signature.Recv() == nil || target.Name() != object.Name()) {
			continue
		}
		t.join(target, node, first)
		if first == 1 && len(fn.FreeVars) == 1 {
			t.load(t.node(target.Params[0]), target.Params[0].Type(), t.node(fn.FreeVars[0]))
		}
	}
}

// join gives the slots of a function value to the function's parameters from the first on, and its
// results to the slots.
func (t *textFlow) join(fn *ssa.Function, node *textNode, first int) {
	if len(fn.Blocks) == 0 {
		return
	}
	for index, parameter := range fn.Params[first:] {
		t.load(t.node(parameter), parameter.Type(), node.slot(index))
	}
	for _, block := range fn.Blocks {
		if returned, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok {
			for index, result := range returned.Results {
				t.assign(node.slot(^index), result)
			}
		}
	}
	node.find().answered = true
}

func (t *textFlow) field(structure types.Type, index int) *textNode {
	owner, ok := t.structs.At(structure.Underlying()).(*textNode)
	if !ok {
		owner = &textNode{mixed: true}
		t.structs.Set(structure.Underlying(), owner)
	}
	key := textField{owner, index}
	if t.fields[key] == nil {
		t.fields[key] = &textNode{mixed: true, storage: true, made: true, kept: true}
	}
	node := t.fields[key].find()
	if named, ok := types.Unalias(structure).(*types.Named); ok && named.Obj().Pkg() != nil && !t.flow.application[named.Obj().Pkg().Path()] && !queuedSQL(structure, index) {
		pkg := named.Obj().Pkg().Path()
		node.refuse("a field of " + pkg + "." + named.Obj().Name())
		t.open = append(t.open, openNode{node, structure.Underlying().(*types.Struct).Field(index).Type(), node.outside, apiPackage(pkg), t.drivers[pkg]})
	}
	return node
}

// queuedSQL reports the text of a queued statement, which only the driver's Queue and the
// application write.
func queuedSQL(structure types.Type, index int) bool {
	pkg, name := typeIdentity(structure)
	return pkg == driverPath && name == "QueuedQuery" && structure.Underlying().(*types.Struct).Field(index).Name() == "SQL"
}

// uncalled marks the storage that a function gets from its caller where no call of it is known.
func (t *textFlow) uncalled() {
	for _, fn := range t.application {
		if len(t.flow.staticCalls[fn]) != 0 || t.values[fn] != nil || t.flow.escaped[fn] || t.flow.invoked(fn) || fn.Parent() != nil || t.wrapped[fn] || t.generic[fn] || instantiated(fn) {
			continue
		}
		parameters := fn.Params
		if fn.Signature.Recv() != nil {
			parameters = parameters[1:]
		}
		for _, parameter := range parameters {
			if sharedType(parameter.Type()) && !(t.dead[fn] && !kept(parameter)) {
				t.node(parameter).ungiven = "the parameter " + parameter.Name() + " of " + fn.String() + ", which no call that this check can find gives a value"
			}
		}
	}
}

// kept reports a parameter that its function stores.
func kept(parameter *ssa.Parameter) bool {
	return slices.ContainsFunc(*parameter.Referrers(), func(use ssa.Instruction) bool {
		store, ok := use.(*ssa.Store)
		if !ok || store.Val != parameter {
			_, put := use.(*ssa.MapUpdate)
			return put
		}
		_, local := store.Addr.(*ssa.Alloc)
		return !local
	})
}

// neverGiven reports a parameter of a function that nothing in a complete program calls. No run of
// the program gives it a value.
func (t *textFlow) neverGiven(value ssa.Value) bool {
	parameter, ok := value.(*ssa.Parameter)
	return ok && t.dead[topLevel(parameter.Parent())] && t.node(parameter).empty()
}

// neverReturned reports what a call of a function value gives where nothing in a complete program
// makes a function that can be the value: the value is nil. One that code takes from an interface of
// another package can be each function of its type that the program gives to an interface.
func (t *textFlow) neverReturned(value ssa.Value) bool {
	if extract, ok := value.(*ssa.Extract); ok {
		value = extract.Tuple
	}
	call, ok := value.(*ssa.Call)
	if !ok || !t.flow.program.complete() || call.Common().IsInvoke() || call.Common().StaticCallee() != nil {
		return false
	}
	target := call.Common().Value
	if _, builtin := target.(*ssa.Builtin); builtin {
		return false
	}
	boxed, _ := t.boxes.At(target.Type()).([]ssa.Value)
	return !slices.ContainsFunc(append(slices.Clone(boxed), target), func(function ssa.Value) bool {
		node := t.node(function)
		return node.made || node.answered || node.outside != ""
	})
}

// receiverSlot is the position of the receiver among what the calls of an interface method pass.
const receiverSlot = -1

// shared is what every call of an interface's method passes or gets at one position.
func (t *textFlow) shared(table map[textSlot]*textNode, name string, signature *types.Signature, index int) *textNode {
	plain := types.NewSignatureType(nil, nil, nil, signature.Params(), signature.Results(), signature.Variadic())
	owner, ok := t.signatures.At(plain).(*textNode)
	if !ok {
		owner = &textNode{mixed: true}
		t.signatures.Set(plain, owner)
	}
	key := textSlot{name, owner, index}
	if table[key] == nil {
		table[key] = &textNode{mixed: true}
	}
	return table[key].find()
}

func (t *textFlow) result(call *ssa.Call, index int) *textNode {
	if _, tuple := call.Type().(*types.Tuple); !tuple {
		return t.node(call)
	}
	if t.results[call] == nil {
		t.results[call] = map[int]*textNode{}
	}
	if t.results[call][index] == nil {
		t.results[call][index] = &textNode{home: call.Parent()}
	}
	return t.results[call][index].find()
}

// assign records that value can become what node holds.
func (t *textFlow) assign(node *textNode, value ssa.Value) {
	switch {
	case sharedType(value.Type()):
		unify(node, t.node(value))
	case textType(value.Type()) || structType(value.Type()):
		node = node.find()
		node.from = append(node.from, value)
	}
}

// fielded reports a struct or a pointer to one, whose text this pass follows by field.
func fielded(typ types.Type) bool {
	if pointer, ok := typ.Underlying().(*types.Pointer); ok {
		typ = pointer.Elem()
	}
	return structType(typ)
}

func structType(typ types.Type) bool {
	_, ok := typ.Underlying().(*types.Struct)
	return ok
}

func (t *textFlow) load(node *textNode, typ types.Type, content *textNode) {
	switch {
	case sharedType(typ):
		unify(node, content)
	case textType(typ) || structType(typ):
		node = node.find()
		node.links = append(node.links, content)
	}
}

func newTextFlow(flow *valueFlow, judged func(ssa.Value) bool) *textFlow {
	t := &textFlow{
		flow: flow, judged: judged, application: flow.functions, values: map[ssa.Value]*textNode{}, results: map[*ssa.Call]map[int]*textNode{},
		fields: map[textField]*textNode{}, parameters: map[textSlot]*textNode{}, returned: map[textSlot]*textNode{},
		read: map[valueKey]readText{}, frames: map[frameKey]*textFrame{}, live: map[*textFrame]liveEdges{}, reads: map[ssa.Value]bool{}, wrapped: map[*ssa.Function]bool{}, containers: map[string]bool{}, generic: map[*ssa.Function]bool{}, outsideMethods: map[string][]outsideMethod{}, drivers: map[string]bool{}, splitting: map[*ssa.Call]bool{},
	}
	packages.Visit(flow.program.SourcePackages, nil, func(pkg *packages.Package) {
		t.drivers[pkg.PkgPath] = apiPackage(pkg.PkgPath)
		for _, imported := range pkg.Imports {
			t.drivers[pkg.PkgPath] = t.drivers[pkg.PkgPath] || t.drivers[imported.PkgPath]
		}
	})
	t.outsideInterfaces()
	for _, fn := range t.application {
		if fn.Signature.Recv() != nil && !fielded(fn.Params[0].Type()) {
			t.containers[fn.Name()] = true
		}
	}
	t.dead = flow.dead()
	for _, fn := range t.application {
		if fn.Signature.Recv() != nil {
			for index, parameter := range fn.Params {
				if slot := t.shared(t.parameters, fn.Name(), fn.Signature, index-1); index != 0 {
					t.load(t.node(parameter), parameter.Type(), slot)
				} else if !fielded(parameter.Type()) {
					t.assert(parameter, parameter.Type(), slot)
				}
			}
		}
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				t.instruction(fn, instruction)
			}
		}
	}
	t.settleAssertions()
	t.settleCopies()
	t.uncalled()
	t.expose()
	t.mix()
	return t
}

func (t *textFlow) instruction(fn *ssa.Function, instruction ssa.Instruction) {
	switch instruction := instruction.(type) {
	case *ssa.Alloc:
		if array, ok := instruction.Type().Underlying().(*types.Pointer).Elem().Underlying().(*types.Array); ok && !fills(instruction, array.Len()) {
			t.node(instruction).element().sparse = true
		}
	case *ssa.MakeSlice:
		if length, ok := instruction.Len.(*ssa.Const); !ok || length.Int64() != 0 {
			t.node(instruction).element().sparse = true
		}
	case *ssa.Store:
		t.assign(t.node(instruction.Addr).element(), instruction.Val)
	case *ssa.Send:
		t.assign(t.node(instruction.Chan).element(), instruction.X)
	case *ssa.Select:
		for _, state := range instruction.States {
			if state.Dir == types.SendOnly {
				t.assign(t.node(state.Chan).element(), state.Send)
			}
		}
	case *ssa.MapUpdate:
		t.assign(t.node(instruction.Map).element(), instruction.Value)
		t.assign(t.node(instruction.Map).keys(), instruction.Key)
	case *ssa.Return:
		if fn.Signature.Recv() != nil {
			for index, result := range instruction.Results {
				slot := t.shared(t.returned, fn.Name(), fn.Signature, index)
				t.assign(slot, result)
				slot.find().answered = true
			}
		}
	case *ssa.Phi:
		for _, edge := range instruction.Edges {
			t.assign(t.node(instruction), edge)
		}
	case *ssa.ChangeType:
		t.assign(t.node(instruction), instruction.X)
		t.convert(instruction.X.Type(), instruction.Type())
	case *ssa.Convert:
		if textType(instruction.Type()) && textType(instruction.X.Type()) {
			t.assign(t.node(instruction), instruction.X)
		} else {
			t.unread(t.node(instruction), instruction.Type(), "a conversion from "+instruction.X.Type().String())
		}
	case *ssa.MultiConvert:
		t.unread(t.node(instruction), instruction.Type(), "a conversion from "+instruction.X.Type().String())
	case *ssa.ChangeInterface:
		t.assign(t.node(instruction), instruction.X)
	case *ssa.SliceToArrayPointer:
		t.assign(t.node(instruction), instruction.X)
	case *ssa.MakeInterface:
		node := t.node(instruction)
		node.from = append(node.from, instruction)
		node.types = append(node.types, instruction.X.Type())
		if _, function := instruction.X.Type().Underlying().(*types.Signature); function {
			boxed, _ := t.boxes.At(instruction.X.Type()).([]ssa.Value)
			t.boxes.Set(instruction.X.Type(), append(boxed, instruction.X))
		}
	case *ssa.TypeAssert:
		if !instruction.CommaOk {
			t.assert(instruction, instruction.AssertedType, t.node(instruction.X))
		}
	case *ssa.Slice:
		if sharedType(instruction.Type()) {
			unify(t.node(instruction), t.node(instruction.X))
			if _, slice := instruction.X.Type().Underlying().(*types.Slice); slice && instruction.High != nil {
				t.node(instruction).element().sparse = true
			}
		}
	case *ssa.UnOp:
		switch instruction.Op {
		case token.MUL:
			t.load(t.node(instruction), instruction.Type(), t.node(instruction.X).element())
		case token.ARROW:
			if !instruction.CommaOk {
				t.receive(t.node(instruction), instruction.Type(), instruction.X)
			}
		}
	case *ssa.Field:
		t.load(t.node(instruction), instruction.Type(), t.field(instruction.X.Type(), instruction.Field))
	case *ssa.IndexAddr:
		unify(t.node(instruction).element(), t.node(instruction.X).element())
	case *ssa.Index:
		if sharedType(instruction.X.Type()) {
			t.load(t.node(instruction), instruction.Type(), t.node(instruction.X))
		}
	case *ssa.Lookup:
		if !instruction.CommaOk && !textType(instruction.X.Type()) {
			t.load(t.node(instruction), instruction.Type(), t.node(instruction.X).element())
		}
	case *ssa.Extract:
		t.extract(instruction)
	case *ssa.MakeClosure:
		target := instruction.Fn.(*ssa.Function)
		for index, binding := range instruction.Bindings {
			t.assign(t.node(target.FreeVars[index]), binding)
		}
		unify(t.node(instruction), t.node(target))
	case ssa.CallInstruction:
		t.call(instruction)
	}
}

// fills reports whether the function writes each element of an array that it makes, as a literal does.
func fills(made *ssa.Alloc, length int64) bool {
	written := map[int64]bool{}
	for _, use := range *made.Referrers() {
		address, ok := use.(*ssa.IndexAddr)
		if !ok {
			continue
		}
		index, constant := address.Index.(*ssa.Const)
		for _, write := range *address.Referrers() {
			if store, ok := write.(*ssa.Store); ok && constant && store.Addr == address {
				written[index.Int64()] = true
			}
		}
	}
	return int64(len(written)) == length
}

// convert joins the fields of two struct types that a conversion makes one.
func (t *textFlow) convert(from, to types.Type) {
	if pointer, ok := from.Underlying().(*types.Pointer); ok {
		if target, ok := to.Underlying().(*types.Pointer); ok {
			from, to = pointer.Elem(), target.Elem()
		}
	}
	structure, ok := from.Underlying().(*types.Struct)
	if !ok || types.Identical(from.Underlying(), to.Underlying()) {
		return
	}
	for index := range structure.NumFields() {
		unify(t.field(from, index), t.field(to, index))
	}
}

func (t *textFlow) extract(instruction *ssa.Extract) {
	node, typ := t.node(instruction), instruction.Type()
	switch tuple := instruction.Tuple.(type) {
	case *ssa.Call:
		t.load(node, typ, t.result(tuple, instruction.Index))
	case *ssa.Lookup:
		if instruction.Index == 0 {
			t.load(node, typ, t.node(tuple.X).element())
		}
	case *ssa.TypeAssert:
		if instruction.Index == 0 {
			t.assert(instruction, typ, t.node(tuple.X))
		}
	case *ssa.Next:
		iterator, ok := tuple.Iter.(*ssa.Range)
		switch {
		case !ok || tuple.IsString:
		case instruction.Index == 1:
			t.load(node, typ, t.node(iterator.X).keys())
		case instruction.Index == 2:
			t.load(node, typ, t.node(iterator.X).element())
		}
	case *ssa.UnOp:
		if instruction.Index == 0 {
			t.receive(node, typ, tuple.X)
		}
	case *ssa.Select:
		received := 2
		for _, state := range tuple.States {
			if state.Dir == types.SendOnly {
				continue
			}
			if received == instruction.Index {
				t.receive(node, typ, state.Chan)
			}
			received++
		}
	default:
		t.unread(node, typ, "an operation that this check does not read")
	}
}

// receive joins what a channel gives to the storage of what is sent. Text itself is not followed
// through a channel.
func (t *textFlow) receive(node *textNode, typ types.Type, channel ssa.Value) {
	if textType(typ) {
		node.refuse("a channel")
		return
	}
	t.load(node, typ, t.node(channel).element())
}

// unread marks a value whose origin this pass does not follow, with the storage that it names.
func (t *textFlow) unread(node *textNode, typ types.Type, reason string) {
	t.unreadFrom(openNode{node: node, typ: typ, reason: reason, driver: true})
}

func (t *textFlow) unreadFrom(holder openNode) {
	if textType(holder.typ) || sharedType(holder.typ) {
		holder.node.refuse(holder.reason)
	}
	if sharedType(holder.typ) {
		t.open = append(t.open, holder)
	}
}

func (t *textFlow) call(instruction ssa.CallInstruction) {
	common := instruction.Common()
	call, _ := instruction.(*ssa.Call)
	if builtin, ok := common.Value.(*ssa.Builtin); ok {
		t.builtin(builtin.Name(), common, call)
		return
	}
	target := common.StaticCallee()
	if target == nil {
		t.dynamic(common, call)
		return
	}
	if !t.flow.isApplication(target) || len(target.Blocks) == 0 {
		t.library(target, common, call)
		return
	}
	if origin := target.Origin(); origin != nil {
		t.generic[origin] = true
	}
	t.pass(target, common.Args)
	if origin := target.Origin(); origin != nil {
		t.pass(origin, common.Args)
	}
	if call == nil {
		return
	}
	for _, block := range target.Blocks {
		if returned, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok {
			for index, result := range returned.Results {
				t.assign(t.result(call, index), result)
			}
		}
	}
}

func (t *textFlow) pass(target *ssa.Function, arguments []ssa.Value) {
	for index, argument := range arguments {
		if parameter := target.Params[index]; t.onlyRead(parameter) {
			t.given(parameter, argument)
		} else {
			t.assign(t.node(parameter), argument)
		}
	}
}

func (t *textFlow) dynamic(common *ssa.CallCommon, call *ssa.Call) {
	if common.IsInvoke() {
		t.invoke(common, call)
		return
	}
	target := t.node(common.Value)
	for index, argument := range common.Args {
		t.assign(target.slot(index), argument)
		if yield, ok := argument.Type().Underlying().(*types.Signature); ok {
			t.iterate(common.Value, argument, yield)
		}
	}
	if call != nil {
		for index := range common.Signature().Results().Len() {
			t.answer(call, index, common.Signature(), target, target.slot(^index))
		}
	}
}

func (t *textFlow) invoke(common *ssa.CallCommon, call *ssa.Call) {
	name, signature := common.Method.Name(), common.Signature()
	if t.containers[name] {
		t.assign(t.shared(t.parameters, name, signature, receiverSlot), common.Value)
	}
	if !t.driverRows(common, call) {
		for index, argument := range common.Args {
			t.assign(t.shared(t.parameters, name, signature, index), argument)
		}
	}
	if call != nil {
		for index := range signature.Results().Len() {
			slot := t.shared(t.returned, name, signature, index)
			t.answer(call, index, signature, slot, slot)
		}
	}
	if pkg := common.Method.Pkg(); pkg == nil || !t.flow.application[pkg.Path()] {
		if pkg != nil && apiPackage(pkg.Path()) && name == "Scan" {
			t.scan(common, call, "interface method "+common.Method.FullName())
		} else if pkg == nil || writesArguments(pkg.Path(), name) {
			t.give(common.Args, "interface method "+common.Method.FullName(), true)
		}
		if call != nil {
			t.take(call, common, "interface method "+common.Method.FullName(), false, true)
		}
	}
}

// answer gives a call through a value what its target returns.
func (t *textFlow) answer(call *ssa.Call, index int, signature *types.Signature, target, slot *textNode) {
	typ := signature.Results().At(index).Type()
	t.load(t.result(call, index), typ, slot)
	if structType(typ) || sharedType(typ) {
		t.unanswered = append(t.unanswered, unansweredCall{target, t.result(call, index), typ})
	}
}

// iterate gives the body of a range over a library iterator the elements that it walks.
func (t *textFlow) iterate(iterator, body ssa.Value, yield *types.Signature) {
	call, ok := iterator.(*ssa.Call)
	if !ok || call.Common().StaticCallee() == nil || t.flow.isApplication(call.Common().StaticCallee()) {
		return
	}
	if parameters := yield.Params(); parameters.Len() != 0 {
		last := parameters.Len() - 1
		t.load(t.node(body).slot(last), parameters.At(last).Type(), t.node(iterator).element())
	}
}

func (t *textFlow) builtin(name string, common *ssa.CallCommon, call *ssa.Call) {
	switch name {
	case "append":
		if call == nil {
			return
		}
		unify(t.node(call), t.node(common.Args[0]))
		if len(common.Args) > 1 {
			t.copied(t.node(call), common.Args[1])
		}
	case "clear":
		t.node(common.Args[0]).element().sparse = true
	case "copy":
		t.copied(t.node(common.Args[0]), common.Args[1])
	case "min", "max":
		if call != nil {
			for _, argument := range common.Args {
				t.assign(t.node(call), argument)
			}
		}
	}
}

func (t *textFlow) copied(target *textNode, source ssa.Value) {
	slice, ok := source.Type().Underlying().(*types.Slice)
	if ok && !sharedType(slice.Elem()) {
		t.copyContent(target.element(), t.node(source).element())
	} else if ok {
		unify(target.element(), t.node(source).element())
	}
}

func libraryIdentity(target *ssa.Function) PrimitiveFunction {
	if origin := target.Origin(); origin != nil {
		target = origin
	}
	object, _ := target.Object().(*types.Func)
	return functionIdentity(object)
}

// keepsNothing names the functions of other modules that write through no argument and give no
// shared storage that this pass must follow.
func keepsNothing(id PrimitiveFunction) bool {
	switch id.Package {
	case "fmt":
		return !strings.Contains(strings.ToLower(id.Name), "scan")
	case "errors", "strconv", "strings", "unicode", "unicode/utf8", "log", "log/slog", "cmp", "math", "time", "path", "regexp":
		return true
	case "encoding/json":
		return strings.HasPrefix(id.Name, "Marshal")
	case "slices", "maps", "sort":
		return true
	}
	return false
}

// writesArguments reports whether a function of another package can write what its arguments name.
// The driver only reads the arguments of a statement, and writes where Scan points it.
func writesArguments(pkg, name string) bool { return !apiPackage(pkg) || name == "Scan" }

func (t *textFlow) library(target *ssa.Function, common *ssa.CallCommon, call *ssa.Call) {
	id := libraryIdentity(target)
	if separator, cut := cuts(id, common); cut && call != nil {
		t.node(call).made = true
		content := t.node(call).element()
		if text, known := foldText(common.Args[0], 0); known {
			for _, part := range cutText(text, separator, id.Name) {
				content.from = append(content.from, ssa.NewConst(constant.MakeString(part), types.Typ[types.String]))
			}
		} else {
			content.splits = append(content.splits, textSplit{call, separator})
		}
		return
	}
	if id.Package == "sync" && id.Receiver == "" && strings.HasPrefix(id.Name, "Once") && call != nil {
		unify(t.node(call), t.node(common.Args[0]))
		return
	}
	if t.collection(id, common, call) || t.written(id, common, call) || t.held(id, common, call) || t.began(id, common, call) || t.collect(id, common, call) {
		return
	}
	if id.Package == driverPath && strings.HasSuffix(id.Receiver, ".Batch") && id.Name == "Queue" {
		queued := target.Signature.Results().At(0).Type().Underlying().(*types.Pointer).Elem()
		for index := range queued.Underlying().(*types.Struct).NumFields() {
			if queuedSQL(queued, index) {
				t.assign(t.field(queued, index), common.Args[1])
			}
		}
		return
	}
	name := id.Package + "." + id.Name
	if !keepsNothing(id) && writesArguments(id.Package, id.Name) && !(id.Package == "reflect" && (id.Name == "TypeOf" || id.Name == "ValueOf" && call != nil && t.flow.onlyMeasured(call))) {
		t.give(common.Args, "a call of "+name, t.drivers[id.Package])
	}
	for _, argument := range common.Args {
		if _, callback := argument.Type().Underlying().(*types.Signature); callback {
			t.give([]ssa.Value{argument}, "a call of "+name, t.drivers[id.Package])
		}
	}
	if call != nil {
		t.take(call, common, "the result of "+name, keepsNothing(id), t.drivers[id.Package])
	}
}

// collection follows the library functions that move elements between containers.
func (t *textFlow) collection(id PrimitiveFunction, common *ssa.CallCommon, call *ssa.Call) bool {
	if call == nil || id.Package != "slices" && id.Package != "maps" {
		return false
	}
	switch id.Package + "." + id.Name {
	case "slices.Clip", "slices.DeleteFunc", "slices.Grow":
		unify(t.node(call), t.node(common.Args[0]))
		return true
	case "slices.SortedFunc", "slices.SortedStableFunc":
		unify(t.node(call).element(), t.node(common.Args[0]).element())
		return true
	case "slices.Clone", "slices.Sorted", "slices.Collect", "slices.Values", "slices.Concat", "slices.Compact":
		for _, argument := range common.Args {
			if id.Name == "Concat" {
				unify(t.node(call), t.node(argument).element())
			}
			unify(t.node(call).element(), t.node(argument).element())
		}
		return true
	case "maps.Keys":
		unify(t.node(call).element(), t.node(common.Args[0]).keys())
		return true
	case "maps.Values":
		unify(t.node(call).element(), t.node(common.Args[0]).element())
		return true
	}
	return false
}

func builderReceiver(id PrimitiveFunction) bool {
	return id.Package == "strings" && strings.HasSuffix(id.Receiver, "Builder")
}

// collected is what the strings.Builder that a pointer names has been given.
func (t *textFlow) collected(builder ssa.Value) *textNode { return t.node(builder).element().keys() }

// written records what goes into a strings.Builder.
func (t *textFlow) written(id PrimitiveFunction, common *ssa.CallCommon, call *ssa.Call) bool {
	if builderReceiver(id) {
		text := t.collected(common.Args[0])
		switch id.Name {
		case "WriteString":
			text.from = append(text.from, common.Args[1])
		case "WriteByte", "WriteRune":
			if _, constant := common.Args[1].(*ssa.Const); constant {
				text.from = append(text.from, common.Args[1])
			} else {
				text.refuse("a computed character")
			}
		case "String", "Len", "Grow", "Reset", "Cap":
		default:
			text.refuse("a strings.Builder " + id.Name)
		}
		return true
	}
	if id.Package != "fmt" || !strings.HasPrefix(id.Name, "Fprint") {
		return false
	}
	box, ok := common.Args[0].(*ssa.MakeInterface)
	if pkg, name := "", ""; ok {
		if pkg, name = typeIdentity(box.X.Type()); pkg == "strings" && name == "Builder" && id.Name == "Fprintf" {
			text := t.collected(box.X)
			if call == nil {
				text.refuse("a format that runs later")
			} else {
				text.formats = append(text.formats, call)
			}
			return true
		}
	}
	t.give(common.Args[:1], "a writer given to fmt."+id.Name, false)
	return true
}

// held follows a value through a library type that only keeps it for a later read.
func (t *textFlow) held(id PrimitiveFunction, common *ssa.CallCommon, call *ssa.Call) bool {
	if id.Receiver == "" || id.Package != "sync" && id.Package != "sync/atomic" || len(common.Args) == 0 {
		return false
	}
	content := t.node(common.Args[0]).element()
	switch id.Name {
	case "Store", "LoadOrStore", "Swap", "CompareAndSwap", "Put":
		for _, argument := range common.Args[1:] {
			t.assign(content, argument)
		}
	case "Load", "LoadAndDelete", "Get", "Do", "Go", "Lock", "Unlock", "RLock", "RUnlock", "TryLock", "Wait", "Add", "Done", "Delete", "Broadcast", "Signal":
	default:
		return false
	}
	if call != nil && common.Signature().Results().Len() != 0 {
		t.load(t.result(call, 0), common.Signature().Results().At(0).Type(), content)
	}
	return true
}

// began follows the driver's functions that give their last argument the transaction that the
// database begins, and return what that function does.
func (t *textFlow) began(id PrimitiveFunction, common *ssa.CallCommon, call *ssa.Call) bool {
	if id.Package != driverPath || id.Receiver != "" || id.Name != "BeginFunc" && id.Name != "BeginTxFunc" {
		return false
	}
	database, body := common.Args[1], common.Args[len(common.Args)-1]
	method := database.Type().Underlying().(*types.Interface).Method(0)
	name, signature := method.Name(), method.Signature()
	if t.containers[name] {
		t.assign(t.shared(t.parameters, name, signature, receiverSlot), database)
	}
	t.assign(t.shared(t.parameters, name, signature, 0), common.Args[0])
	if len(common.Args) == 4 {
		t.assign(t.shared(t.parameters, name, signature, 1), common.Args[2])
	}
	target, transaction := t.node(body), signature.Results().At(0).Type()
	t.load(target.slot(0), transaction, t.shared(t.returned, name, signature, 0))
	reason := "the transaction of " + id.Package + "." + id.Name
	t.unreadFrom(openNode{node: target.slot(0), typ: transaction, reason: reason, reads: true, driver: true})
	if call != nil {
		t.answer(call, 0, body.Type().Underlying().(*types.Signature), target, target.slot(^0))
		t.take(call, common, "the result of "+id.Package+"."+id.Name, true, true)
	}
	return true
}

// give marks storage that code outside the application receives and can write or call.
func (t *textFlow) give(arguments []ssa.Value, reason string, driver bool) {
	for _, argument := range arguments {
		if sharedType(argument.Type()) {
			t.open = append(t.open, openNode{node: t.node(argument), typ: argument.Type(), reason: reason, driver: driver})
		}
	}
}

// take marks what a function of another package gives. That gives the other package nothing new to
// write to, but one that writes can have filled a struct that it gives.
func (t *textFlow) take(call *ssa.Call, common *ssa.CallCommon, reason string, reads, driver bool) {
	results := common.Signature().Results()
	for index := range results.Len() {
		typ := results.At(index).Type()
		t.unreadFrom(openNode{t.result(call, index), typ, reason, true, driver})
		if !reads {
			t.outside = append(t.outside, outsideType{typ, reason, driver})
		}
	}
}

// outsideUse is how code outside the application meets a value: it holds it, it can be the one that
// made it, and it can call the methods of what it holds by their names.
type outsideUse uint8

const (
	heldOutside outsideUse = 1 << iota
	fromOutside
	namedOutside
	// unansweredInside is a value of a function that this pass cannot name, which can be one of the
	// application and so can write each field.
	unansweredInside
	// readOutside is storage of a holder that only gives values.
	readOutside
	// driverOutside is a holder that knows the driver.
	driverOutside
)

// namesMethods reports a call that hands a value to a package that calls methods by their names.
func namesMethods(reason string) bool {
	return slices.ContainsFunc([]string{"text/template.", "html/template.", "net/rpc."}, func(name string) bool { return strings.Contains(reason, name) })
}

// expose marks what code outside the application can fill or call through a value that it holds:
// the contents of the storage, the fields of each struct, and the parameters of each function.
func (t *textFlow) expose() {
	reached := typeutil.Map{}
	type held struct {
		node *textNode
		view *types.Interface
	}
	seen := map[held]outsideUse{}
	var views typeutil.Map
	unanswered, reads, driver := false, false, false
	var visit func(types.Type, string)
	var open func(*textNode, types.Type, string)
	visit = func(typ types.Type, reason string) {
		use := heldOutside
		if namesMethods(reason) {
			use |= namedOutside
		}
		if unanswered {
			use |= unansweredInside
		}
		if driver {
			use |= driverOutside
		}
		before, _ := reached.At(typ).(outsideUse)
		if before&use == use {
			return
		}
		reached.Set(typ, before|use)
		if _, iface := typ.Underlying().(*types.Interface); !iface {
			t.exposeMethods(typ, reason, driver)
		}
		switch underlying := typ.Underlying().(type) {
		case *types.Pointer:
			visit(underlying.Elem(), reason)
		case *types.Slice:
			visit(underlying.Elem(), reason)
		case *types.Array:
			visit(underlying.Elem(), reason)
		case *types.Chan:
			visit(underlying.Elem(), reason)
		case *types.Map:
			visit(underlying.Key(), reason)
			visit(underlying.Elem(), reason)
		case *types.Struct:
			for index := range underlying.NumFields() {
				if queuedSQL(typ, index) {
					continue
				}
				field, member := t.field(typ, index), underlying.Field(index)
				if inside := !member.Exported() && !member.Embedded() && member.Pkg() != nil && t.flow.application[member.Pkg().Path()]; inside && !unanswered {
					continue
				}
				field.refuse(reason)
				open(field, member.Type(), reason)
				visit(member.Type(), reason)
			}
		}
	}
	open = func(node *textNode, typ types.Type, reason string) {
		node = node.find()
		use := heldOutside
		if node.outside != "" {
			use |= fromOutside
		}
		if namesMethods(reason) {
			use |= namedOutside
		}
		if unanswered {
			use |= unansweredInside
		}
		if driver {
			use |= driverOutside
		}
		if reads {
			use = readOutside | use&fromOutside
		}
		view := methodView(&views, typ)
		if (seen[held{node, view}]|seen[held{node: node}])&use == use {
			return
		}
		seen[held{node, view}] |= use
		holds := func(dynamic types.Type) bool {
			return view == nil || types.IsInterface(dynamic) || types.Implements(dynamic, view)
		}
		if node.exposed == "" {
			node.exposed = reason
		}
		if !reads {
			for _, typ := range slices.Clone(node.types) {
				if holds(typ) {
					visit(typ, reason)
				}
			}
			for _, value := range slices.Clone(node.from) {
				if box, ok := value.(*ssa.MakeInterface); ok && sharedType(box.X.Type()) && holds(box.X.Type()) {
					open(t.node(box.X), box.X.Type(), reason)
				}
			}
		}
		if node.outside != "" {
			for _, taken := range slices.Clone(node.asserted) {
				if !t.declared(taken.typ) && holds(taken.typ) {
					t.node(taken.value).refuse(reason)
					open(t.node(taken.value), taken.typ, reason)
				}
			}
		}
		key, elem := contentTypes(typ)
		for _, content := range []struct {
			node *textNode
			typ  types.Type
		}{{node.elem, elem}, {node.key, key}} {
			if content.node != nil {
				content.node.refuse(reason)
				open(content.node, content.typ, reason)
			}
		}
		for _, index := range slices.Sorted(maps.Keys(node.slots)) {
			slot := node.slots[index]
			if index >= 0 || use&fromOutside != 0 {
				slot.refuse(reason)
			}
			open(slot, slotType(typ, index), reason)
		}
	}
	next := 0
	openAll := func() {
		for ; next < len(t.open); next++ {
			reads, driver = t.open[next].reads, t.open[next].driver
			open(t.open[next].node, t.open[next].typ, t.open[next].reason)
		}
		reads, driver = false, false
	}
	openAll()
	for _, outside := range t.outside {
		driver = outside.driver
		visit(outside.typ, outside.reason)
	}
	driver = true
	for _, call := range t.unanswered {
		target := call.target.find()
		if unanswered = !target.answered && target.ungiven != "" && !t.flow.program.complete(); unanswered {
			reason := "a function that is " + target.ungiven
			open(call.result, call.typ, reason)
			visit(call.typ, reason)
		}
	}
	unanswered, driver, next = false, false, 0
	openAll()
}

// methodView is the interface that limits what a type can hold, one for all identical types, or nil
// where every value fits.
func methodView(views *typeutil.Map, typ types.Type) *types.Interface {
	if typ == nil {
		return nil
	}
	iface, ok := typ.Underlying().(*types.Interface)
	if !ok || iface.NumMethods() == 0 {
		return nil
	}
	if known, ok := views.At(iface).(*types.Interface); ok {
		return known
	}
	views.Set(iface, iface)
	return iface
}

// contentTypes gives the types of the keys and the elements of a container.
func contentTypes(typ types.Type) (key, elem types.Type) {
	if typ == nil {
		return nil, nil
	}
	switch typ := typ.Underlying().(type) {
	case *types.Pointer:
		return nil, typ.Elem()
	case *types.Slice:
		return nil, typ.Elem()
	case *types.Array:
		return nil, typ.Elem()
	case *types.Chan:
		return nil, typ.Elem()
	case *types.Map:
		return typ.Key(), typ.Elem()
	}
	return nil, nil
}

// slotType is the type of a parameter, from 0, or a result, from ^0 down, of a function type.
func slotType(typ types.Type, index int) types.Type {
	if typ == nil {
		return nil
	}
	signature, ok := typ.Underlying().(*types.Signature)
	if !ok {
		return nil
	}
	tuple := signature.Params()
	if index < 0 {
		tuple, index = signature.Results(), ^index
	}
	if index >= tuple.Len() {
		return nil
	}
	return tuple.At(index).Type()
}

// mix marks the content of each container that more than one function or call can share.
func (t *textFlow) mix() {
	seen := map[*textNode]bool{}
	var visit func(*textNode, bool)
	visit = func(node *textNode, mixed bool) {
		if node = node.find(); seen[node] && (node.mixed || !mixed) {
			return
		}
		seen[node] = true
		node.mixed = node.mixed || mixed
		for _, content := range []*textNode{node.elem, node.key} {
			if content != nil {
				content = content.find()
				content.kept = content.kept || node.made || node.outside != ""
				visit(content, node.mixed)
			}
		}
		for _, slot := range node.slots {
			visit(slot, true)
		}
	}
	for _, nodes := range []map[textSlot]*textNode{t.parameters, t.returned} {
		for _, node := range nodes {
			visit(node, true)
		}
	}
	for _, node := range t.fields {
		visit(node, true)
	}
	for _, node := range t.values {
		visit(node, false)
	}
	for _, results := range t.results {
		for _, node := range results {
			visit(node, false)
		}
	}
}

// outsideInterfaces reads the methods of each interface that another module declares. Code outside
// the application calls a method of an application's type only through one of them.
func (t *textFlow) outsideInterfaces() {
	packages.Visit(t.flow.program.SourcePackages, nil, func(pkg *packages.Package) {
		if t.flow.application[pkg.PkgPath] {
			return
		}
		for _, file := range pkg.Syntax {
			ast.Inspect(file, func(node ast.Node) bool {
				declared, ok := node.(*ast.InterfaceType)
				if !ok || pkg.TypesInfo == nil {
					return true
				}
				iface, ok := pkg.TypesInfo.TypeOf(declared).(*types.Interface)
				if !ok {
					return true
				}
				for index := range iface.NumExplicitMethods() {
					if method := iface.ExplicitMethod(index); method.Exported() {
						t.outsideMethods[method.Name()] = append(t.outsideMethods[method.Name()], outsideMethod{method.Signature(), t.drivers[pkg.PkgPath]})
					}
				}
				return true
			})
		}
	})
}

// outsideMethod is a method of an interface that another module declares.
type outsideMethod struct {
	signature *types.Signature
	driver    bool
}

// calledOutside reports whether another module that holds a value can call its method. A module that
// does not use the driver knows none of the interfaces of those that do.
func (t *textFlow) calledOutside(method *types.Func, named, driver bool) bool {
	if !method.Exported() {
		return false
	}
	return named || slices.ContainsFunc(t.outsideMethods[method.Name()], func(declared outsideMethod) bool {
		if declared.driver && !driver {
			return false
		}
		signature := declared.signature
		return parameterized(signature) || types.Identical(signature.Params(), method.Signature().Params()) && types.Identical(signature.Results(), method.Signature().Results())
	})
}

// parameterized reports a signature that depends on the type arguments of its interface.
func parameterized(signature *types.Signature) bool {
	return slices.ContainsFunc([]*types.Tuple{signature.Params(), signature.Results()}, func(tuple *types.Tuple) bool {
		for index := range tuple.Len() {
			if mentionsParameter(tuple.At(index).Type(), map[types.Type]bool{}) {
				return true
			}
		}
		return false
	})
}

// declared reports a type of the application, which only the application makes a value of. What
// another module writes to such a value shows where the module gets it.
func (t *textFlow) declared(typ types.Type) bool {
	pkg, _ := typeIdentity(typ)
	return t.flow.application[pkg]
}

func (t *textFlow) exposeMethods(typ types.Type, reason string, driver bool) {
	for _, receiver := range []types.Type{typ, types.NewPointer(typ)} {
		methods := t.flow.program.SSA.MethodSets.MethodSet(receiver)
		for index := range methods.Len() {
			object, _ := methods.At(index).Obj().(*types.Func)
			if object == nil || object.Pkg() == nil || !t.flow.application[object.Pkg().Path()] || !t.calledOutside(object, namesMethods(reason), driver) {
				continue
			}
			method := t.flow.program.SSA.FuncValue(object)
			if method == nil || len(method.Params) == 0 {
				continue
			}
			for _, parameter := range method.Params[1:] {
				t.node(parameter).refuse(reason + ", which can call " + method.String())
				t.open = append(t.open, openNode{node: t.node(parameter), typ: parameter.Type(), reason: reason, driver: driver})
			}
			for _, block := range method.Blocks {
				if returned, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok {
					t.give(returned.Results, reason+", which can call "+method.String()+" and write to what it gives", driver)
				}
			}
		}
	}
}

func mentionsParameter(typ types.Type, seen map[types.Type]bool) bool {
	if seen[typ] {
		return false
	}
	seen[typ] = true
	switch typ := types.Unalias(typ).(type) {
	case *types.TypeParam:
		return true
	case *types.Pointer:
		return mentionsParameter(typ.Elem(), seen)
	case *types.Slice:
		return mentionsParameter(typ.Elem(), seen)
	case *types.Array:
		return mentionsParameter(typ.Elem(), seen)
	case *types.Chan:
		return mentionsParameter(typ.Elem(), seen)
	case *types.Map:
		return mentionsParameter(typ.Key(), seen) || mentionsParameter(typ.Elem(), seen)
	case *types.Signature:
		return parameterized(typ)
	case *types.Named:
		if arguments := typ.TypeArgs(); arguments != nil {
			for index := range arguments.Len() {
				if mentionsParameter(arguments.At(index), seen) {
					return true
				}
			}
		}
	}
	return false
}
