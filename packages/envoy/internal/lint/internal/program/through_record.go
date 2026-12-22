package program

import (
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
// (Package.Through), and its reading.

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

// OpenRead is a ThroughOpen with its names read: Interface "" for none.
type OpenRead struct {
	Callee, Interface         string
	Param                     int
	Own, Others               []string
	OwnDynamic, OthersDynamic bool
}

// OpenReads is opens, of pkg's records, with their names read.
func (pkg *Package) OpenReads(opens []ThroughOpen) []OpenRead {
	reads := make([]OpenRead, len(opens))
	for index, open := range opens {
		read := OpenRead{Callee: pkg.Strings[open.Callee], Param: open.Param, OwnDynamic: open.OwnDynamic, OthersDynamic: open.OthersDynamic}
		if open.Interface > 0 {
			read.Interface = pkg.Strings[open.Interface-1]
		}
		for _, method := range open.Own {
			read.Own = append(read.Own, pkg.Strings[method])
		}
		for _, method := range open.Others {
			read.Others = append(read.Others, pkg.Strings[method])
		}
		reads[index] = read
	}
	return reads
}

// Key is a text that names open whole, by which a reader keeps each open once.
func (open OpenRead) Key() string {
	return strings.Join([]string{open.Callee, open.Interface, strconv.Itoa(open.Param), strings.Join(open.Own, ","), strings.Join(open.Others, ","),
		strconv.FormatBool(open.OwnDynamic), strconv.FormatBool(open.OthersDynamic)}, "|")
}

// throughState is what recordThrough has read so far of a parameter of one function: opens by
// their keys (OpenRead.key), each read here keeping its methods' functions until the record is
// written (throughOpen).
type throughState struct {
	writes  bool
	at      token.Pos
	opens   map[string]throughOpen
	returns bool
}

// throughOpen is an open of a throughState: its names, and for one read in this package the
// methods of Opening, which the record keeps only where their own records hold anything, and
// whether the call is handed a func value besides (Opening.Calls).
type throughOpen struct {
	read        OpenRead
	own, others []*types.Func
	calls       bool
}

func (s throughState) equal(other throughState) bool {
	return s.writes == other.writes && s.at == other.at && s.returns == other.returns &&
		maps.EqualFunc(s.opens, other.opens, func(throughOpen, throughOpen) bool { return true })
}

// throughFunc is one declared function of the package as recordThrough reads it: its body's read,
// its receiver and parameters (receiver first, nil where it has none), and their states.
type throughFunc struct {
	n      *node
	read   *ThroughRead
	params []*types.Var
	states []throughState
}

// recordThrough writes Package.Through: what each declared function's body, and each function of
// the module it hands a parameter to, does with what the parameter reaches, read to a fixed point
// across the package's functions and from closure's records of the packages it imports. A function
// the package declares with no body writes through each of its parameters.
func (b *builder) recordThrough(closure map[string]*Package) {
	info := b.pass.TypesInfo
	bounds := map[types.Type]int{}
	funcs := map[*types.Func]*throughFunc{}
	var order []*throughFunc
	for _, n := range b.nodes {
		if n.object == nil || n.object.Name() == "init" && n.sig.Recv() == nil {
			continue
		}
		f := &throughFunc{n: n, read: readThrough(info, n.body, bounds)}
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
				fn.Params = append(fn.Params, ThroughParam{Param: -1, Writes: true, At: b.pos(decl.Pos())})
			}
			for index := range sig.Params().Len() {
				if SharesMemory(sig.Params().At(index).Type()) {
					fn.Params = append(fn.Params, ThroughParam{Param: index, Writes: true, At: b.pos(decl.Pos())})
				}
			}
			if len(fn.Params) > 0 {
				unbodied = append(unbodied, fn)
			}
		}
	}
	// of is what fn does with what its parameter param reaches: from this package's states read so
	// far, or from the closure's record of its own package.
	of := func(fn *types.Func, param int) (writes bool, opens []throughOpen, returns bool) {
		if fn.Pkg() == nil {
			return true, nil, true
		}
		if fn.Pkg().Path() == b.pkg.Path {
			f := funcs[fn]
			if f == nil || param+1 >= len(f.states) {
				return true, nil, true
			}
			state := f.states[param+1]
			return state.writes, slices.Collect(maps.Values(state.opens)), state.returns
		}
		pkg := closure[fn.Pkg().Path()]
		if pkg == nil {
			return true, nil, true
		}
		record := pkg.throughOf(functionName(fn), param)
		for _, open := range pkg.OpenReads(record.Opens) {
			opens = append(opens, throughOpen{read: open})
		}
		return record.Writes, opens, record.Returns
	}
	returns := func(arg CallArg) bool {
		fn, iface := ThroughCallee(info, arg.Call)
		switch {
		case fn != nil && fn.Pkg() != nil && report.InModule(fn.Pkg().Path()):
			_, _, answers := of(fn, arg.Param)
			return answers
		case fn != nil && iface == "":
			return OutsideHolds(info, arg)
		}
		return true
	}
	callers := map[*types.Func][]*throughFunc{}
	for _, f := range order {
		for _, flow := range f.read.Flows {
			calls := []*ast.CallExpr{flow.Call}
			for _, from := range flow.From {
				for _, via := range from.Via {
					calls = append(calls, via.Call)
				}
			}
			for _, c := range calls {
				if c == nil {
					continue
				}
				if fn, _ := ThroughCallee(info, c); fn != nil && funcs[fn] != nil && !slices.Contains(callers[fn], f) {
					callers[fn] = append(callers[fn], f)
				}
			}
		}
	}
	openings := map[ast.Expr]*throughOpen{}
	opening := func(flow VarFlow) (*throughOpen, bool) {
		if held, ok := openings[flow.Arg]; ok {
			return held, held != nil
		}
		open, ok := OpeningOf(info, flow.Call, flow.Param, flow.Arg)
		if !ok {
			openings[flow.Arg] = nil
			return nil, false
		}
		held := &throughOpen{read: open.Read(), own: open.Own, others: open.Others, calls: open.Calls}
		openings[flow.Arg] = held
		return held, true
	}
	queue := slices.Clone(order)
	queued := map[*throughFunc]bool{}
	for _, f := range order {
		queued[f] = true
	}
	for len(queue) > 0 {
		f := queue[0]
		queue = queue[1:]
		queued[f] = false
		changed := false
		for slot, param := range f.params {
			if param == nil || !SharesMemory(param.Type()) {
				continue
			}
			state := throughState{opens: map[string]throughOpen{}}
			write := func(at token.Pos) {
				if !state.writes || at < state.at {
					state.at = at
				}
				state.writes = true
			}
			depths := f.read.Depths(map[*types.Var]int{param: 1}, returns)
			for _, each := range f.read.Writes {
				if each.Changes(depths) {
					write(each.At)
				}
			}
			for _, flow := range f.read.Flows {
				if flow.Kind == FlowLink {
					continue
				}
				if _, ok := flow.Reaching(depths, returns); !ok {
					continue
				}
				switch flow.Kind {
				case FlowStore:
					write(flow.At)
				case FlowReturn:
					state.returns = true
				case FlowHand:
					if open, ok := opening(flow); ok {
						if open.calls {
							write(flow.At)
							continue
						}
						state.opens[open.read.Key()] = *open
						continue
					}
					fn, _ := ThroughCallee(info, flow.Call)
					if fn == nil {
						write(flow.At)
						continue
					}
					writes, opens, _ := of(fn, flow.Param)
					if writes {
						write(flow.At)
					}
					for _, open := range opens {
						state.opens[open.read.Key()] = open
					}
				}
			}
			if !state.equal(f.states[slot]) {
				f.states[slot] = state
				changed = true
			}
		}
		if changed {
			for _, caller := range callers[f.n.object] {
				if !queued[caller] {
					queued[caller] = true
					queue = append(queue, caller)
				}
			}
		}
	}
	// recorded reports whether method's own record holds anything, which a ThroughOpen keeps it
	// for.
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
	methods := func(read []string, held []*types.Func) []int {
		var kept []int
		if held == nil {
			for _, name := range read {
				kept = append(kept, b.str(name))
			}
			return kept
		}
		for _, method := range held {
			if recorded(method) {
				kept = append(kept, b.str(TextName(method)))
			}
		}
		return kept
	}
	through := unbodied
	for _, f := range order {
		fn := ThroughFunc{Name: f.n.name}
		for slot, state := range f.states {
			if !state.writes && !state.returns && len(state.opens) == 0 {
				continue
			}
			record := ThroughParam{Param: slot - 1, Writes: state.writes, Returns: state.returns, At: Pos{File: -1}}
			if state.writes {
				record.At = b.pos(state.at)
			}
			for _, key := range slices.Sorted(maps.Keys(state.opens)) {
				open := state.opens[key]
				written := ThroughOpen{Callee: b.str(open.read.Callee), Param: open.read.Param, OwnDynamic: open.read.OwnDynamic,
					OthersDynamic: open.read.OthersDynamic, Own: methods(open.read.Own, open.own), Others: methods(open.read.Others, open.others)}
				if open.read.Interface != "" {
					written.Interface = b.str(open.read.Interface) + 1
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
}
