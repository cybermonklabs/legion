package program

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// The record of what each declared function does with what its parameters reach
// (Package.Through), of what the values its opens are handed hold (Package.ThroughValues), and of
// what a value of each named type the package declares holds (Package.ThroughTypes); and their
// reading.

// ThroughOf is what fn, a function of the module, does with what its parameter param reaches
// (ThroughParam, -1 for the receiver), and the package whose Strings and Files that names; a
// function no package of the closure declares is read as one that writes through it.
func (p *Program) ThroughOf(fn *types.Func, param int) (ThroughParam, *Package) {
	pkg := p.Package(fn.Pkg().Path())
	if pkg == nil {
		return ThroughParam{Param: param, Writes: true, At: Pos{File: -1}}, nil
	}
	return pkg.throughOf(functionName(fn), param), pkg
}

// ThroughNamed is each record of the function of the module name names, by TextName, and the
// package whose Strings and Files they name; none where it has none, which a function does
// whose body changes nothing its parameters reach and hands them nowhere (Package.Through).
func (p *Program) ThroughNamed(name string) ([]ThroughParam, *Package) {
	slash := strings.LastIndex(name, "/")
	for at := slash + 1; at < len(name); at++ {
		if name[at] != '.' {
			continue
		}
		pkg := p.Package(name[:at])
		if pkg == nil {
			continue
		}
		index, found := slices.BinarySearchFunc(pkg.Through, name[at+1:], func(fn ThroughFunc, name string) int { return strings.Compare(fn.Name, name) })
		if !found {
			return nil, pkg
		}
		return pkg.Through[index].Params, pkg
	}
	return nil, nil
}

// TypeRead is a ThroughType with its keys read.
type TypeRead struct {
	Value          *Holding
	Names, Methods []string
}

// ThroughType is the record of the named type of the module key ("<path>.<name>")
// (Package.ThroughTypes), with its keys read; false where its package records none.
func (p *Program) ThroughType(key string) (TypeRead, bool) {
	dot := strings.LastIndex(key, ".")
	if dot < 0 {
		return TypeRead{}, false
	}
	pkg := p.Package(key[:dot])
	if pkg == nil {
		return TypeRead{}, false
	}
	index, found := slices.BinarySearchFunc(pkg.ThroughTypes, key[dot+1:], func(t ThroughType, name string) int { return strings.Compare(t.Name, name) })
	if !found {
		return TypeRead{}, false
	}
	return pkg.TypeRead(pkg.ThroughTypes[index]), true
}

// TypeRead is record, one of pkg's ThroughTypes or ThroughOutside, with its keys read.
func (pkg *Package) TypeRead(record ThroughType) TypeRead {
	return TypeRead{Value: pkg.heldOf(record.Value), Names: pkg.StringsOf(record.Names), Methods: pkg.StringsOf(record.Methods)}
}

// throughOf is the record of pkg's function name for its parameter param; none where
// Package.Through holds none.
func (pkg *Package) throughOf(name string, param int) ThroughParam {
	index, found := slices.BinarySearchFunc(pkg.Through, name, func(fn ThroughFunc, name string) int { return strings.Compare(fn.Name, name) })
	if !found {
		return ThroughParam{Param: param}
	}
	for _, each := range pkg.Through[index].Params {
		if each.Param == param {
			return each
		}
	}
	return ThroughParam{Param: param}
}

// StringsOf is Strings[h] for each h of indexes.
func (pkg *Package) StringsOf(indexes []int) []string {
	held := make([]string, 0, len(indexes))
	for _, index := range indexes {
		held = append(held, pkg.Strings[index])
	}
	return held
}

// heldOf is value with its keys read.
func (pkg *Package) heldOf(value ThroughValue) *Holding {
	return &Holding{Root: pkg.StringsOf(value.Root), Objects: pkg.StringsOf(value.Objects), Contents: pkg.StringsOf(value.Contents),
		Interfaces: pkg.StringsOf(value.Interfaces), Returns: pkg.StringsOf(value.Returns), Instances: pkg.StringsOf(value.Instances), Wide: value.Wide,
		Funcs: value.Funcs}
}

// HeldRef is a Holding: one a read of types made (Held), or ThroughValues[Index] of Pkg's records,
// which Read reads. Two refs to the same record are equal, so a reader can keep each once.
type HeldRef struct {
	Held  *Holding
	Pkg   *Package
	Index int
}

// Read is the Holding ref names.
func (ref HeldRef) Read() *Holding {
	if ref.Pkg == nil {
		return ref.Held
	}
	return ref.Pkg.heldOf(ref.Pkg.ThroughValues[ref.Index])
}

// OpenRead is a ThroughOpen with its names read: Interface and Marker "" for none.
type OpenRead struct {
	Callee, Interface, Marker string
	Param, Depth, Bound       int
	Own, Others               HeldRef
}

// OpenReads is opens, of pkg's records, with their names read.
func (pkg *Package) OpenReads(opens []ThroughOpen) []OpenRead {
	reads := make([]OpenRead, len(opens))
	for index, open := range opens {
		read := OpenRead{Callee: pkg.Strings[open.Callee], Param: open.Param, Depth: open.Depth, Bound: open.Bound,
			Own: HeldRef{Pkg: pkg, Index: open.Own}, Others: HeldRef{Pkg: pkg, Index: open.Others}}
		if open.Interface > 0 {
			read.Marker = pkg.Strings[open.Interface-1]
			read.Interface, _, _ = MarkerOf(read.Marker)
		}
		reads[index] = read
	}
	return reads
}

// Below is open as it reaches what a caller hands, depth below the value that caller hands, its
// own parameter's at depth 1 (ThroughOpen.Depth), kept no deeper than depthCap, which holds more
// memory, not less, and keeps the depths a chain of calls reads finite; false where its callee
// cannot reach it, deeper than open.Bound.
func (open OpenRead) Below(depth int) (OpenRead, bool) {
	below := open.Depth + depth - 1
	open.Depth = min(below, depthCap)
	return open, below <= open.Bound
}

// At is open handed a value whose memory a caller hands lies depth below it, no deeper than
// depthCap (Below), and whose type lets a write reach bound below it.
func (open OpenRead) At(depth, bound int) OpenRead {
	open.Depth, open.Bound = min(depth, depthCap), bound
	return open
}

// OpenKey names an OpenRead whole, by which a reader keeps each once.
type OpenKey struct {
	Callee, Marker      string
	Param, Depth, Bound int
	Own, Others         HeldRef
}

// Key is open's OpenKey.
func (open OpenRead) Key() OpenKey {
	return OpenKey{Callee: open.Callee, Marker: open.Marker, Param: open.Param, Depth: open.Depth, Bound: open.Bound, Own: open.Own, Others: open.Others}
}

// openID names an open of a throughState but for its depth and bound, which the state keeps the
// widest of: the shallowest depth and the deepest bound, which hold more memory, not less.
type openID struct {
	callee, marker string
	param          int
	own, others    HeldRef
}

func (open OpenRead) id() openID {
	return openID{callee: open.Callee, marker: open.Marker, param: open.Param, own: open.Own, others: open.Others}
}

// throughState is what recordThrough has read so far of a parameter of one function: whether one
// of its writes reaches the caller's memory, the first such place and the deepest it reaches
// (ThroughParam.Depth), its opens (openID), and whether a result holds it.
type throughState struct {
	writes  bool
	at      token.Pos
	depth   int
	opens   map[openID]OpenRead
	returns bool
}

// open keeps read among s's opens, as wide as the widest of the same open (openID).
func (s *throughState) open(read OpenRead) {
	id := read.id()
	if held, ok := s.opens[id]; ok {
		read.Depth, read.Bound = min(read.Depth, held.Depth), max(read.Bound, held.Bound)
	}
	s.opens[id] = read
}

func (s throughState) equal(other throughState) bool {
	return s.writes == other.writes && s.at == other.at && s.depth == other.depth && s.returns == other.returns &&
		maps.EqualFunc(s.opens, other.opens, func(x, y OpenRead) bool { return x.Depth == y.Depth && x.Bound == y.Bound })
}

// writeDepth is how far below the value a caller hands a write reaches that reaches bound below a
// value whose memory of that caller's lies depth below it: unbounded where bound is.
func writeDepth(bound, depth int) int {
	if bound >= unbounded {
		return unbounded
	}
	return bound - depth + 1
}

// throughFunc is one declared function of the package as recordThrough reads it: its body's read,
// held only while its component of the call graph is read (throughComponents), its receiver and
// parameters (receiver first, nil where it has none), and their states.
type throughFunc struct {
	n      *node
	read   *ThroughRead
	params []*types.Var
	states []throughState
}

// throughOpening is what recordThrough reads of a call whose code the summary does not read,
// handed a value: the open (Opening.Read), and whether the call is handed a func value besides
// (Opening.Calls).
type throughOpening struct {
	read  OpenRead
	calls bool
}

// recordThrough writes Package.Through: what each declared function's body, and each function of
// the module it hands a parameter to, does with what the parameter reaches, read to a fixed point
// across the package's functions and from closure's records of the packages it imports. A function
// the package declares with no body writes through each of its parameters. It writes besides
// Package.ThroughValues, what the values its opens are handed hold, and Package.ThroughTypes.
func (b *builder) recordThrough(closure map[string]*Package) {
	info := b.pass.TypesInfo
	known := newTypeCache()
	funcs := map[*types.Func]*throughFunc{}
	var order []*throughFunc
	for _, n := range b.nodes {
		if n.object == nil || n.object.Name() == "init" && n.sig.Recv() == nil {
			continue
		}
		f := &throughFunc{n: n}
		f.params = append(f.params, n.sig.Recv())
		for param := range n.sig.Params().Variables() {
			f.params = append(f.params, param)
		}
		f.states = make([]throughState, len(f.params))
		funcs[n.object] = f
		order = append(order, f)
	}
	var unbodied []ThroughFunc
	for _, file := range b.sources {
		for _, declared := range file.Decls {
			decl, ok := declared.(*ast.FuncDecl)
			if !ok || decl.Body != nil {
				continue
			}
			object, ok := info.Defs[decl.Name].(*types.Func)
			if !ok {
				continue
			}
			fn := ThroughFunc{Name: functionName(object)}
			sig := object.Signature()
			if receiver := sig.Recv(); receiver != nil && SharesMemory(receiver.Type()) {
				fn.Params = append(fn.Params, ThroughParam{Param: -1, Writes: true, At: b.pos(decl.Pos()), Depth: unbounded})
			}
			for index := range sig.Params().Len() {
				if SharesMemory(sig.Params().At(index).Type()) {
					fn.Params = append(fn.Params, ThroughParam{Param: index, Writes: true, At: b.pos(decl.Pos()), Depth: unbounded})
				}
			}
			if len(fn.Params) > 0 {
				unbodied = append(unbodied, fn)
			}
		}
	}
	// of is what fn, a function of the module, does with what its parameter param reaches: from
	// this package's states read so far, or from the closure's record of its own package, read once.
	closed := map[string][]OpenRead{}
	of := func(fn *types.Func, param int) (writes bool, depth int, own map[openID]OpenRead, opens []OpenRead) {
		if fn.Pkg().Path() == b.pkg.Path {
			f := funcs[fn]
			if f == nil || param+1 >= len(f.states) {
				return true, unbounded, nil, nil
			}
			state := f.states[param+1]
			return state.writes, state.depth, state.opens, nil
		}
		pkg := closure[fn.Pkg().Path()]
		if pkg == nil {
			return true, unbounded, nil, nil
		}
		record := pkg.throughOf(functionName(fn), param)
		name := TextName(fn) + "#" + strconv.Itoa(param)
		opens, read := closed[name]
		if !read {
			opens = pkg.OpenReads(record.Opens)
			closed[name] = opens
		}
		return record.Writes, record.Depth, nil, opens
	}
	// answers is whether fn's result can hold what its parameter param reaches, as of reads it.
	answers := func(fn *types.Func, param int) bool {
		if fn.Pkg().Path() == b.pkg.Path {
			f := funcs[fn]
			return f == nil || param+1 >= len(f.states) || f.states[param+1].returns
		}
		pkg := closure[fn.Pkg().Path()]
		return pkg == nil || pkg.throughOf(functionName(fn), param).Returns
	}
	outside := map[CallArg]bool{}
	returns := func(arg CallArg) bool {
		fn, iface := ThroughCallee(info, arg.Call)
		switch {
		case fn == nil && iface == "":
			return true
		case fn != nil && fn.Pkg() != nil && report.InModule(fn.Pkg().Path()):
			return answers(fn, arg.Param)
		}
		held, ok := outside[arg]
		if !ok {
			held = ResultHolds(info, arg)
			outside[arg] = held
		}
		return held
	}
	// callees is each function of the package each function's body, its literals' included, calls.
	callees := map[*throughFunc][]*throughFunc{}
	for _, f := range order {
		ast.Inspect(f.n.body, func(visited ast.Node) bool {
			if c, ok := visited.(*ast.CallExpr); ok {
				if fn, _ := ThroughCallee(info, c); fn != nil && funcs[fn] != nil && !slices.Contains(callees[f], funcs[fn]) {
					callees[f] = append(callees[f], funcs[fn])
				}
			}
			return true
		})
	}
	openings := map[ast.Expr]*throughOpening{}
	opening := func(flow VarFlow) (*throughOpening, bool) {
		if held, ok := openings[flow.Arg]; ok {
			return held, held != nil
		}
		open, ok := OpeningOf(info, known.describe, flow.Call, flow.Param, flow.Arg)
		if !ok {
			openings[flow.Arg] = nil
			return nil, false
		}
		held := &throughOpening{read: open.Read(), calls: open.Calls}
		openings[flow.Arg] = held
		return held, true
	}
	// evaluate reads f's states again from its body's read and its callees' states, and reports
	// whether one changed.
	evaluate := func(f *throughFunc) bool {
		changed := false
		for slot, param := range f.params {
			if param == nil || !SharesMemory(param.Type()) {
				continue
			}
			state := throughState{opens: map[openID]OpenRead{}}
			write := func(at token.Pos, depth int) {
				if !state.writes || at < state.at {
					state.at = at
				}
				state.writes, state.depth = true, max(state.depth, depth)
			}
			depths := f.read.Depths(map[*types.Var]int{param: 1}, returns)
			for _, each := range f.read.Writes {
				if !each.Changes(depths) {
					continue
				}
				depth, _ := depths.Of(each.Var, each.Field)
				if each.Addressed {
					write(each.At, unbounded)
					continue
				}
				write(each.At, writeDepth(each.Depth, depth))
			}
			for _, flow := range f.read.Flows {
				if flow.Kind == FlowLink {
					continue
				}
				_, below, ok := flow.Reaching(depths, returns)
				if !ok {
					continue
				}
				switch flow.Kind {
				case FlowStore, FlowWrite:
					write(flow.At, writeDepth(flow.Bound, below))
				case FlowReturn:
					state.returns = true
				case FlowHand:
					if open, ok := opening(flow); ok {
						if open.calls {
							write(flow.At, writeDepth(flow.Bound, below))
							continue
						}
						state.open(open.read.At(below, flow.Bound))
						continue
					}
					fn, _ := ThroughCallee(info, flow.Call)
					if fn == nil || fn.Pkg() == nil {
						write(flow.At, writeDepth(flow.Bound, below))
						continue
					}
					writes, depth, own, opens := of(fn, flow.Param)
					if writes && depth >= below {
						write(flow.At, writeDepth(depth, below))
					}
					for _, open := range own {
						if read, reaches := open.Below(below); reaches {
							state.open(read)
						}
					}
					for _, open := range opens {
						if read, reaches := open.Below(below); reaches {
							state.open(read)
						}
					}
				}
			}
			if !state.equal(f.states[slot]) {
				f.states[slot] = state
				changed = true
			}
		}
		return changed
	}
	// Each component of the call graph is read to its fixed point after every component it calls,
	// so only its own functions' reads are held at once.
	for _, component := range throughComponents(order, callees) {
		queued := map[*throughFunc]bool{}
		for _, f := range component {
			f.read = readThrough(info, f.n.body, known)
			queued[f] = true
		}
		queue := slices.Clone(component)
		for len(queue) > 0 {
			f := queue[0]
			queue = queue[1:]
			queued[f] = false
			if !evaluate(f) {
				continue
			}
			for _, caller := range component {
				if !queued[caller] && slices.Contains(callees[caller], f) {
					queued[caller] = true
					queue = append(queue, caller)
				}
			}
		}
		for _, f := range component {
			f.read = nil
		}
	}
	through := unbodied
	values := b.newValueTable()
	for _, f := range order {
		fn := ThroughFunc{Name: f.n.name}
		for slot, state := range f.states {
			if !state.writes && !state.returns && len(state.opens) == 0 {
				continue
			}
			record := ThroughParam{Param: slot - 1, Writes: state.writes, Depth: state.depth, Returns: state.returns, At: Pos{File: -1}}
			if state.writes {
				record.At = b.pos(state.at)
			}
			opens := slices.SortedFunc(maps.Values(state.opens), func(x, y OpenRead) int {
				return cmp.Or(strings.Compare(x.Callee, y.Callee), strings.Compare(x.Marker, y.Marker), cmp.Compare(x.Param, y.Param),
					strings.Compare(values.text(x.Own), values.text(y.Own)), strings.Compare(values.text(x.Others), values.text(y.Others)))
			})
			for _, open := range opens {
				written := ThroughOpen{Callee: b.str(open.Callee), Param: open.Param, Depth: open.Depth, Bound: open.Bound, Own: values.index(open.Own),
					Others: values.index(open.Others)}
				if open.Marker != "" {
					written.Interface = b.str(open.Marker) + 1
				}
				record.Opens = append(record.Opens, written)
			}
			fn.Params = append(fn.Params, record)
		}
		if len(fn.Params) > 0 {
			through = append(through, fn)
		}
	}
	slices.SortFunc(through, func(x, y ThroughFunc) int { return strings.Compare(x.Name, y.Name) })
	b.pkg.Through = through
	// recorded reports whether method's own record holds anything, which a ThroughType keeps it for.
	recorded := func(method *types.Func) bool {
		method = method.Origin()
		if method.Pkg().Path() == b.pkg.Path {
			f := funcs[method]
			return f == nil || slices.ContainsFunc(f.states, func(state throughState) bool {
				return state.writes || state.returns || len(state.opens) > 0
			})
		}
		pkg := closure[method.Pkg().Path()]
		if pkg == nil {
			return true
		}
		_, found := slices.BinarySearchFunc(pkg.Through, functionName(method), func(fn ThroughFunc, name string) int { return strings.Compare(fn.Name, name) })
		return found
	}
	b.recordThroughTypes(known.describe, recorded, closure)
}

// throughComponents is order's functions in the strongly connected components of the graph of
// callees, each component after every component it calls (Tarjan's).
func throughComponents(order []*throughFunc, callees map[*throughFunc][]*throughFunc) [][]*throughFunc {
	index, low := map[*throughFunc]int{}, map[*throughFunc]int{}
	onStack := map[*throughFunc]bool{}
	var stack []*throughFunc
	var components [][]*throughFunc
	var visit func(*throughFunc)
	visit = func(f *throughFunc) {
		index[f], low[f] = len(index), len(index)
		stack = append(stack, f)
		onStack[f] = true
		for _, callee := range callees[f] {
			if _, seen := index[callee]; !seen {
				visit(callee)
				low[f] = min(low[f], low[callee])
			} else if onStack[callee] {
				low[f] = min(low[f], index[callee])
			}
		}
		if low[f] != index[f] {
			return
		}
		var component []*throughFunc
		for {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[top] = false
			component = append(component, top)
			if top == f {
				break
			}
		}
		components = append(components, component)
	}
	for _, f := range order {
		if _, seen := index[f]; !seen {
			visit(f)
		}
	}
	return components
}

// valueTable keeps each Holding the records name in Package.ThroughValues once, by its ref and by
// what it holds, and the text each ref's Holding reads as, which orders a record's opens.
type valueTable struct {
	b      *builder
	byRef  map[HeldRef]int
	byText map[string]int
	texts  map[HeldRef]string
}

func (b *builder) newValueTable() *valueTable {
	return &valueTable{b: b, byRef: map[HeldRef]int{}, byText: map[string]int{}, texts: map[HeldRef]string{}}
}

// index is the index in Package.ThroughValues of ref's Holding.
func (t *valueTable) index(ref HeldRef) int {
	if index, ok := t.byRef[ref]; ok {
		return index
	}
	value := t.b.throughValue(ref.Read())
	text := heldText(value)
	index, ok := t.byText[text]
	if !ok {
		index = len(t.b.pkg.ThroughValues)
		t.b.pkg.ThroughValues = append(t.b.pkg.ThroughValues, value)
		t.byText[text] = index
	}
	t.byRef[ref] = index
	return index
}

// text is ref's Holding as one text of its keys.
func (t *valueTable) text(ref HeldRef) string {
	if text, ok := t.texts[ref]; ok {
		return text
	}
	held := ref.Read()
	text := strings.Join(slices.Concat(held.Root, []string{"|"}, held.Objects, []string{"|"}, held.Contents, []string{"|"}, held.Interfaces,
		[]string{"|"}, held.Returns, []string{"|"}, held.Instances), ",") + strconv.FormatBool(held.Wide) + strconv.FormatBool(held.Funcs)
	t.texts[ref] = text
	return text
}

// throughValue is held as the package's summary keeps it.
func (b *builder) throughValue(held *Holding) ThroughValue {
	indexes := func(keys []string) []int {
		if len(keys) == 0 {
			return nil
		}
		held := make([]int, len(keys))
		for index, key := range keys {
			held[index] = b.str(key)
		}
		return held
	}
	return ThroughValue{Root: indexes(held.Root), Objects: indexes(held.Objects), Contents: indexes(held.Contents), Interfaces: indexes(held.Interfaces),
		Returns: indexes(held.Returns), Instances: indexes(held.Instances), Wide: held.Wide, Funcs: held.Funcs}
}

// heldText is a text that names value whole, as the package's Strings index its keys.
func heldText(value ThroughValue) string {
	var text strings.Builder
	for _, list := range [][]int{value.Root, value.Objects, value.Contents, value.Interfaces, value.Returns, value.Instances} {
		for _, index := range list {
			text.WriteString(strconv.Itoa(index))
			text.WriteByte(',')
		}
		text.WriteByte('|')
	}
	text.WriteString(strconv.FormatBool(value.Wide))
	text.WriteString(strconv.FormatBool(value.Funcs))
	return text.String()
}

// recordThroughTypes writes Package.ThroughTypes: each named type the package's files declare, at
// package level or in a function, that is no interface and holds more than itself, by its name,
// with what its values hold (Describer.record) and its pointer's method set: each method's name,
// and each method of the module whose own record holds anything (recorded). Types of one name, of
// different functions, keep what each holds. It writes besides Package.ThroughOutside: each named
// type outside the module that the package's records stop at, or an interface they read through,
// and that no package of closure records, so each is recorded once in the module.
func (b *builder) recordThroughTypes(describe *Describer, recorded func(*types.Func) bool, closure map[string]*Package) {
	var declared []*types.TypeName
	for ident, object := range b.pass.TypesInfo.Defs {
		if typeName, ok := object.(*types.TypeName); ok && !typeName.IsAlias() && b.inSource(ident.Pos()) {
			declared = append(declared, typeName)
		}
	}
	slices.SortFunc(declared, func(x, y *types.TypeName) int {
		return cmp.Or(strings.Compare(x.Name(), y.Name()), cmp.Compare(x.Pos(), y.Pos()))
	})
	byName := map[string]*Holding{}
	names := map[string][]string{}
	methods := map[string][]string{}
	for _, typeName := range declared {
		named, ok := typeName.Type().(*types.Named)
		if !ok || types.IsInterface(named) {
			continue
		}
		set := types.NewMethodSet(types.NewPointer(named))
		if _, basic := named.Underlying().(*types.Basic); basic && set.Len() == 0 {
			continue
		}
		name := typeName.Name()
		held := describe.record(named)
		if was, ok := byName[name]; ok {
			held = describe.Merge([]*Holding{was, held})
		}
		byName[name] = held
		for selection := range set.Methods() {
			method := selection.Obj().(*types.Func)
			if !slices.Contains(names[name], method.Name()) {
				names[name] = append(names[name], method.Name())
			}
			if types.IsInterface(method.Signature().Recv().Type()) || method.Pkg() == nil || !report.InModule(method.Pkg().Path()) || !recorded(method) {
				continue
			}
			if text := TextName(method.Origin()); !slices.Contains(methods[name], text) {
				methods[name] = append(methods[name], text)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		record := ThroughType{Name: name, Value: b.throughValue(byName[name])}
		for _, each := range names[name] {
			record.Names = append(record.Names, b.str(each))
		}
		slices.Sort(methods[name])
		for _, each := range methods[name] {
			record.Methods = append(record.Methods, b.str(each))
		}
		b.pkg.ThroughTypes = append(b.pkg.ThroughTypes, record)
	}
	held := map[string]bool{}
	for _, pkg := range closure {
		for _, record := range pkg.ThroughOutside {
			held[record.Name] = true
		}
	}
	for queue := describe.takeOutside(); len(queue) > 0; queue = describe.takeOutside() {
		for _, named := range queue {
			key := typeKey(named)
			if held[key] {
				continue
			}
			held[key] = true
			record := ThroughType{Name: key, Value: b.throughValue(describe.record(named))}
			for selection := range types.NewMethodSet(types.NewPointer(named)).Methods() {
				record.Names = append(record.Names, b.str(selection.Obj().Name()))
			}
			b.pkg.ThroughOutside = append(b.pkg.ThroughOutside, record)
		}
	}
	slices.SortFunc(b.pkg.ThroughOutside, func(x, y ThroughType) int { return strings.Compare(x.Name, y.Name) })
}
