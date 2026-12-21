package capabilitycensus

import (
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// funcs is what a func value can be: the functions it names, the parameters of the function it is
// read in that hold it (for a call's path to follow, funcsOf), with hold the parameters of other
// functions that hold it, a captured one (captured) or one written into a variable or a field
// (held), inert where it can be a value that calls nothing the census reads (nil, a function the
// census holds none of, the result of a call outside the module, a test seam Census.Seams names),
// seams each variable or field it can be that only test code sets and Census.Seams does not name,
// and unread where it can be a value the census cannot follow.
type funcs struct {
	fns      []*node
	params   []int
	held     []paramKey
	captured []paramKey
	seams    []string
	inert    bool
	unread   bool
}

func (f *funcs) add(more funcs) {
	for _, fn := range more.fns {
		if !slices.Contains(f.fns, fn) {
			f.fns = append(f.fns, fn)
		}
	}
	for _, param := range more.params {
		if !slices.Contains(f.params, param) {
			f.params = append(f.params, param)
		}
	}
	for _, key := range more.held {
		if !slices.Contains(f.held, key) {
			f.held = append(f.held, key)
		}
	}
	for _, key := range more.captured {
		if !slices.Contains(f.captured, key) {
			f.captured = append(f.captured, key)
		}
	}
	for _, name := range more.seams {
		if !slices.Contains(f.seams, name) {
			f.seams = append(f.seams, name)
		}
	}
	f.inert = f.inert || more.inert
	f.unread = f.unread || more.unread
}

// paramKey is a parameter of a function followed to every call of the function.
type paramKey struct {
	fn    *node
	param int
}

// storedKey is a variable or a field whose writes are followed.
type storedKey string

// funcsKey is a func value of a call of a function, read once: the value it calls through (index
// throughIndex), or its argument at index (-1 its receiver).
type funcsKey struct {
	fn    *node
	call  *call
	index int
}

// throughIndex is the funcsKey index of the value a call runs through.
const throughIndex = -2

// callFuncs is what v, a ReadFuncCall of n's, calls through can be (funcsOf), read once for its
// call.
func (r *reader) callFuncs(n *node, v value) funcs {
	key := funcsKey{fn: n, call: v.call, index: throughIndex}
	if held, ok := r.funcsRead[key]; ok && v.call != nil {
		return held
	}
	var all funcs
	for _, each := range v.of {
		all.add(r.funcsOf(n, each, false, false, map[any]bool{}))
	}
	if v.call != nil {
		r.funcsRead[key] = all
	}
	return all
}

// argumentFuncs is what argument index of c, a call of n's, can be as a func value (funcsOf), read
// once for the call.
func (r *reader) argumentFuncs(n *node, c *call, index int) funcs {
	key := funcsKey{fn: n, call: c, index: index}
	if held, ok := r.funcsRead[key]; ok && c != nil {
		return held
	}
	all := r.funcsOf(n, r.funcArgument(n, c, index), false, false, map[any]bool{})
	if c != nil {
		r.funcsRead[key] = all
	}
	return all
}

// funcsOf is what v, a func value read in n, can be, by the rules an error value is followed by: a
// function literal or a named function; nil, a function the census holds none of (program.ReadInert)
// and the result of a call outside the module (program.ReadOutside, a context's cancel function),
// which call none it reads (inert); the result of a call, followed into the returns of each
// function the call runs, a parameter of that function read at the call; a parameter of n, kept
// for the call's path to follow, or, with sites, followed into its argument at every call of n
// (paramFuncs); a capture, read as the variable in the function that declares it, whose
// parameters are followed at every call of that function; a value a variable or a field holds,
// through the functions and the parameters the program writes there (storedFuncs). With hold, a
// parameter of the function that declares a capture (captured), and one written into a variable
// or a field (held), is kept for the walk to read at the calls that pass it. Any other value is
// unread.
func (r *reader) funcsOf(n *node, v value, sites, hold bool, seen map[any]bool) funcs {
	switch v.kind {
	case program.ReadFunc:
		return funcs{fns: []*node{v.target}}
	case program.ReadNil, program.ReadInert, program.ReadOutside:
		return funcs{inert: true}
	case program.ReadEither:
		var all funcs
		for _, each := range v.of {
			all.add(r.funcsOf(n, each, sites, hold, seen))
		}
		return all
	case program.ReadParam:
		if !sites {
			return funcs{params: []int{v.number}}
		}
		return r.paramFuncs(n, v.number, seen)
	case program.ReadResult:
		return r.resultFuncs(n, v, sites, hold, seen)
	case program.ReadCapture:
		var all funcs
		for _, each := range v.of {
			if !hold {
				all.add(r.funcsOf(v.frame, each, true, false, seen))
				continue
			}
			got := r.funcsOf(v.frame, each, false, true, seen)
			for _, param := range got.params {
				got.captured = append(got.captured, paramKey{v.frame, param})
			}
			got.params = nil
			all.add(got)
		}
		return all
	case program.ReadStored:
		return r.storedFuncs(v.name, hold, seen)
	}
	return funcs{unread: true}
}

// resultFuncs is what result v.number of v.call, a call of n's, can be as a func value: each func
// value the returns of each function the call runs give, where a parameter of that function is
// read at the call. A call of a method of an interface that a type outside the module can be the
// value of, and a call of a function the census does not hold or a walk stop holds, is unread.
func (r *reader) resultFuncs(n *node, v value, sites, hold bool, seen map[any]bool) funcs {
	if strings.HasPrefix(v.name, program.InterfaceResult) && (v.call == nil || r.outsideInterface(strings.TrimPrefix(v.name, program.InterfaceResult))) {
		return funcs{unread: true}
	}
	callees := r.followed(v.call)
	if len(callees) == 0 {
		return funcs{unread: true}
	}
	key := followKey{call: v.call, result: v.number}
	if seen[key] {
		return funcs{}
	}
	seen[key] = true
	defer delete(seen, key)
	var all funcs
	for _, callee := range callees {
		if r.walkStopped[callee.name] {
			all.unread = true
			continue
		}
		for _, from := range r.funcReturnsOf(callee, v.number) {
			got := r.funcsOf(callee, from, false, hold, seen)
			all.add(funcs{fns: got.fns, held: got.held, captured: got.captured, inert: got.inert, unread: got.unread})
			for _, param := range got.params {
				all.add(r.funcsOf(n, r.funcArgument(n, v.call, param), sites, hold, seen))
			}
		}
	}
	return all
}

// paramFuncs is what parameter param of n (-1 its receiver) can be as a func value at every call
// of n the program holds. It is unread where n is a function literal, or a function its program
// takes as a value, whose calls through the value the census cannot list, and where the program
// holds no call of n.
func (r *reader) paramFuncs(n *node, param int, seen map[any]bool) funcs {
	key := paramKey{n, param}
	if seen[key] {
		return funcs{}
	}
	seen[key] = true
	defer delete(seen, key)
	if r.takenAsValue(n) {
		return funcs{unread: true}
	}
	callers := r.callersOf(n)
	if len(callers) == 0 {
		return funcs{unread: true}
	}
	var all funcs
	for _, each := range callers {
		all.add(r.funcsOf(each.fn, r.funcArgument(each.fn, each.call, param), true, false, seen))
	}
	return all
}

// storedFuncs is what the variable or field key holds as a func value, or as the elements of a
// slice, an array or a map of them: each function the program writes there, each parameter it
// writes there, followed at every call of its function, or, with hold, kept (held), each result of
// a call it writes there, followed into the returns of what the call runs (resultFuncs), and what
// each variable or field it copies there holds (program.StoredCopies); inert where a write stores
// a value that calls nothing the census reads (program.StoredInert). A key no non-test file
// writes, and one only a setter no call of the program runs writes (its function's parameter),
// is a test seam: one Census.Seams names calls nothing, and one it does not name is reported
// (funcs.seams). A key Census.Seams names that a non-test file writes anything else, or that a
// setter a call of the program runs writes, is reported too (seamStored, seamSetters). It is
// unread where a write stores any other value, takes the key's address or writes its element type
// through another slice, and where a function written there is one the census does not hold.
func (r *reader) storedFuncs(key string, hold bool, seen map[any]bool) funcs {
	if seen[storedKey(key)] {
		return funcs{}
	}
	seen[storedKey(key)] = true
	defer delete(seen, storedKey(key))
	name := r.storedName(key)
	_, seam := r.seams[name]
	if seam {
		r.seamsMet[name] = true
	}
	fns, params, open, written := r.prog.StoredIn(key)
	switch {
	case !written && seam:
		return funcs{inert: true}
	case !written:
		return funcs{seams: []string{name}}
	}
	if seam && (open || len(fns) > 0 || r.prog.StoredInert(key) || len(r.prog.StoredCopies(key)) > 0 || len(r.prog.StoredResults(key)) > 0) {
		r.seamStored[name] = true
	}
	if open {
		return funcs{unread: true}
	}
	all := funcs{inert: r.prog.StoredInert(key)}
	for _, fn := range fns {
		if each := r.nodes[fn]; each != nil {
			all.add(funcs{fns: []*node{each}})
		} else {
			all.unread = true
		}
	}
	for _, each := range params {
		holder := r.nodes[each.Func]
		testOnly := holder != nil && !r.takenAsValue(holder) && len(r.callersOf(holder)) == 0
		if seam && holder != nil && !testOnly {
			if r.seamSetters[name] == nil {
				r.seamSetters[name] = map[*node]bool{}
			}
			r.seamSetters[name][holder] = true
		}
		switch {
		case holder == nil:
			all.unread = true
		case seam && testOnly:
			all.inert = true
		case hold:
			all.add(funcs{held: []paramKey{{holder, each.Param}}})
		default:
			all.add(r.paramFuncs(holder, each.Param, seen))
		}
	}
	for _, copied := range r.prog.StoredCopies(key) {
		all.add(r.storedFuncs(copied, hold, seen))
	}
	for _, each := range r.prog.StoredResults(key) {
		holder := r.nodes[each.Func]
		var held *call
		if holder != nil {
			for _, c := range holder.calls {
				if c.site == each.Func.Calls[each.Call] {
					held = c
				}
			}
		}
		if held == nil {
			all.unread = true
			continue
		}
		all.add(r.resultFuncs(holder, value{kind: program.ReadResult, call: held, number: each.Result}, true, hold, seen))
	}
	return all
}

// funcArgument is where the argument index of c, a call of n's, comes from as a func value, index
// -1 its receiver: read from n's syntax in package api, and from the call's func arguments
// (program.Call.Funcs) in any other package. A wrap call of routeLayers' loop passes the next
// layer, which every walk enters from the route table (readLayers), so it brings no function.
func (r *reader) funcArgument(n *node, c *call, index int) value {
	unread := value{kind: program.ReadUnread, name: "argument the census reads nothing of"}
	switch {
	case c == nil:
		return unread
	case r.layerTable.calls[c].runs == "wrap":
		return value{kind: program.ReadNil}
	case n.api:
		if c.expr == nil {
			return unread
		}
		var argument ast.Expr
		switch {
		case index < 0:
			argument = program.FuncReceiver(r.pass.TypesInfo, c.expr)
		case index < len(c.expr.Args) && !(c.expr.Ellipsis.IsValid() && index == len(c.expr.Args)-1):
			argument = c.expr.Args[index]
		}
		if argument == nil {
			return unread
		}
		v := value{kind: program.ReadEither}
		for _, origin := range r.sinkOf(n).FuncOrigins(argument) {
			v.of = append(v.of, r.origin(n, origin))
		}
		return v
	case c.site != nil:
		at := slices.IndexFunc(c.site.Call.Funcs, func(each program.ArgFrom) bool { return each.Index == index })
		if at < 0 {
			return unread
		}
		v := value{kind: program.ReadEither}
		for _, read := range c.site.Call.Funcs[at].From {
			v.of = append(v.of, r.read(n, read))
		}
		return v
	}
	return unread
}

// funcReturnsOf is where n's result index, a func value, comes from at its returns: read from n's
// syntax in package api, and from its summary (program.Function.FuncReturns) in any other.
func (r *reader) funcReturnsOf(n *node, index int) []value {
	var from []value
	switch {
	case n.api:
		for _, returned := range r.sinkOf(n).FuncReturns() {
			if returned.Result == index {
				for _, origin := range returned.From {
					from = append(from, r.origin(n, origin))
				}
			}
		}
	case n.fn != nil:
		for _, returned := range n.fn.Function.FuncReturns {
			if returned.Result == index {
				for _, read := range returned.From {
					from = append(from, r.read(n, read))
				}
			}
		}
	default:
		return []value{{kind: program.ReadUnread}}
	}
	return from
}

// captured is variable, a capture of n, a function literal of package api, read as a func value
// in the function of package api that declares it (program.Sink.Captured); unread where no
// function of package api declares it, or where that function assigns it after n.
func (r *reader) captured(n *node, variable *types.Var) value {
	unread := value{kind: program.ReadUnread, name: "capture " + variable.Name()}
	if n.lit == nil {
		return unread
	}
	var frame *node
	for _, each := range r.all {
		if !each.api || each.body == nil || each == n || each.body.Pos() > n.lit.Pos() || n.lit.End() > each.body.End() {
			continue
		}
		var sig *types.Signature
		switch {
		case each.object != nil:
			sig = each.object.Signature()
		case each.lit != nil:
			sig, _ = r.pass.TypesInfo.TypeOf(each.lit).(*types.Signature)
		}
		declared := each.body.Pos() <= variable.Pos() && variable.Pos() < each.body.End()
		if sig != nil {
			declared = declared || sig.Recv() == variable || slices.Contains(slices.Collect(sig.Params().Variables()), variable) ||
				slices.Contains(slices.Collect(sig.Results().Variables()), variable)
		}
		if declared && (frame == nil || each.body.Pos() > frame.body.Pos()) {
			frame = each
		}
	}
	if frame == nil {
		return unread
	}
	origins, ok := r.sinkOf(frame).Captured(variable, n.lit.Pos())
	if !ok {
		return unread
	}
	v := value{kind: program.ReadCapture, frame: frame}
	for _, origin := range origins {
		v.of = append(v.of, r.origin(frame, origin))
	}
	return v
}

// caller is one call of a function, and the function whose body makes it.
type caller struct {
	fn   *node
	call *call
}

// callersOf is each call of the program that runs n itself, with its arguments: one that names n,
// an implementation of an interface method it names, or a variable or a field that holds n
// (program.CallSite.Runs), and a call of package api's syntax that names n.
func (r *reader) callersOf(n *node) []caller {
	if r.callers == nil {
		r.callers = map[*node][]caller{}
		for _, each := range r.all {
			for _, c := range each.calls {
				for _, callee := range r.runs(c) {
					r.callers[callee] = append(r.callers[callee], caller{fn: each, call: c})
				}
			}
		}
	}
	return r.callers[n]
}

// runs is each function c runs itself with its arguments (callersOf).
func (r *reader) runs(c *call) []*node {
	var runs []*node
	if c.site != nil {
		for fn := range c.site.Runs() {
			if each := r.nodes[fn]; each != nil && !slices.Contains(runs, each) {
				runs = append(runs, each)
			}
		}
		return runs
	}
	if c.called != nil {
		if callee := r.byObject[c.called.Origin()]; callee != nil {
			runs = append(runs, callee)
		}
	}
	return runs
}

// takenAsValue reports whether n is a function literal, or a function a package of the program
// takes as a value (program.Package.Taken): one some calls run through a value. A function a row
// of routeLayerTable names is one only where a file takes it besides its row, since the rows'
// calls are routeLayers' and judgeStep's loops (readLayers).
func (r *reader) takenAsValue(n *node) bool {
	if r.taken == nil {
		r.taken = map[string]bool{}
		for _, pkg := range r.prog.Packages {
			for _, name := range pkg.Taken {
				r.taken[name] = true
			}
		}
	}
	for _, row := range r.layerTable.rows {
		if slices.Contains(slices.Collect(maps.Values(row.named)), n) {
			return r.layerTable.taken[n.object.Origin()]
		}
	}
	name := textName(n)
	return name == "" || r.taken[name]
}

// conversion is a conversion to an interface of the module (program.Conversion), from the type or
// the interface from.
type conversion struct {
	from         string
	via, outside bool
}

// interfaceValues is each conversion a program makes to each interface of the module, and, once
// read, whether a type outside the module can be each one's value (outside).
type interfaceValues struct {
	conversions map[string][]conversion
	outsides    map[string]bool
}

func newInterfaceValues(packages []*program.Package) *interfaceValues {
	values := &interfaceValues{conversions: map[string][]conversion{}, outsides: map[string]bool{}}
	for _, pkg := range packages {
		for _, each := range pkg.Conversions {
			to := pkg.Strings[each.Interface]
			values.conversions[to] = append(values.conversions[to], conversion{from: pkg.Strings[each.From], via: each.Via, outside: each.Outside})
		}
	}
	return values
}

// outside reports whether a type outside the module can be the value of the interface key: a
// conversion converts a value of such a type to it, or to an interface of the module whose values
// it takes.
func (values *interfaceValues) outside(key string) bool {
	if outside, ok := values.outsides[key]; ok {
		return outside
	}
	visited := map[string]bool{}
	var reaches func(key string) bool
	reaches = func(key string) bool {
		if visited[key] {
			return false
		}
		visited[key] = true
		for _, each := range values.conversions[key] {
			if each.outside || each.via && reaches(each.from) {
				return true
			}
		}
		return false
	}
	values.outsides[key] = reaches(key)
	return values.outsides[key]
}

// outsideInterface reports whether a type outside the module can be the value of the interface
// key in the program (interfaceValues).
func (r *reader) outsideInterface(key string) bool {
	if r.interfaces == nil {
		r.interfaces = newInterfaceValues(r.prog.Packages)
	}
	return r.interfaces.outside(key)
}

// readFuncCallees adds to each call through a func value each function the value can be (funcsOf),
// for the follow, and reads what a walk enters at each call (call.walk). A walk enters, through a
// func value, what the value can be on the route's own path: a parameter of the calling function,
// of the function that declares a capture, or written into a variable or a field (held) is left
// to the calls that pass it, where the walk enters what they pass, wherever each call of that
// function passes a value the census follows (attributable); a call no route walks the function
// of (run.startup) is entered here too, and so is everything at every call where some call is not
// attributable. Each function a call passes as an argument is entered at the call. Where the value
// or an argument is one the census cannot read, the walk enters all the call's callees, its site's
// targets among them. A call routeLayerTable's rows settle (readLayers) runs what they name there,
// for the walk and the follow alike.
func (r *reader) readFuncCallees() {
	for _, n := range r.all {
		for _, c := range n.calls {
			if _, settled := r.layerTable.calls[c]; settled {
				c.walk = c.callees
				continue
			}
			through, ok := r.throughValue(n, c)
			c.walk = make([]*node, 0, len(c.callees))
			if !ok {
				c.walk = append(c.walk, c.callees...)
			}
			unread := false
			if ok {
				for _, fn := range r.funcsOf(n, through, false, false, map[any]bool{}).fns {
					if !fn.renders && r.inProduction(fn) && !slices.Contains(c.callees, fn) {
						c.callees = append(c.callees, fn)
					}
				}
				unread = r.walkFuncs(c, r.funcsOf(n, through, false, true, map[any]bool{}))
			}
			for _, index := range r.funcArguments(n, c) {
				unread = r.walkFuncs(c, r.funcsOf(n, r.funcArgument(n, c, index), false, true, map[any]bool{})) || unread
			}
			if unread {
				for _, fn := range c.callees {
					if !slices.Contains(c.walk, fn) {
						c.walk = append(c.walk, fn)
					}
				}
			}
		}
	}
}

// walkFuncs adds what got can be to what a walk enters at c (call.walk, call.startup), and reports
// whether got, or a parameter it holds that no call attributes, is one the census cannot read. A
// parameter written into a variable or a field is entered as each call of its writer passes it
// where no route walks that call (call.startup); a captured one only as the walk's own call of the
// function that declares it passes it, which the walk enters at that call.
func (r *reader) walkFuncs(c *call, got funcs) bool {
	add := func(fns []*node) []*node {
		var added []*node
		for _, fn := range fns {
			if fn != nil && !fn.renders && r.inProduction(fn) && !slices.Contains(added, fn) {
				added = append(added, fn)
			}
		}
		return added
	}
	for _, fn := range add(got.fns) {
		if !slices.Contains(c.walk, fn) {
			c.walk = append(c.walk, fn)
		}
	}
	unread := got.unread
	for _, key := range append(slices.Clone(got.held), got.captured...) {
		if r.attributable(key, map[paramKey]bool{}) {
			continue
		}
		wide := r.paramFuncs(key.fn, key.param, map[any]bool{})
		unread = unread || wide.unread
		for _, fn := range add(wide.fns) {
			if !slices.Contains(c.walk, fn) {
				c.walk = append(c.walk, fn)
			}
		}
	}
	for _, key := range got.held {
		if !r.attributable(key, map[paramKey]bool{}) {
			continue
		}
		for _, each := range r.callersOf(key.fn) {
			passed := r.funcsOf(each.fn, r.funcArgument(each.fn, each.call, key.param), false, true, map[any]bool{})
			fns := passed.fns
			for _, param := range passed.params {
				fns = append(fns, r.paramFuncs(each.fn, param, map[any]bool{}).fns...)
			}
			for _, held := range append(slices.Clone(passed.held), passed.captured...) {
				fns = append(fns, r.paramFuncs(held.fn, held.param, map[any]bool{}).fns...)
			}
			c.startup = append(c.startup, passedAt{caller: each.fn, fns: add(fns)})
		}
	}
	return unread
}

// attributable reports whether every call of key's function passes key's parameter a value the
// census follows: functions, or a parameter of the calling function or of another that holds one,
// each attributable in turn. A function a call runs through a value the census cannot list
// (takenAsValue), and one no call runs, is not.
func (r *reader) attributable(key paramKey, seen map[paramKey]bool) bool {
	if held, ok := r.attributed[key]; ok {
		return held
	}
	if seen[key] {
		return true
	}
	seen[key] = true
	callers := r.callersOf(key.fn)
	held := !r.takenAsValue(key.fn) && len(callers) > 0
	for _, each := range callers {
		if !held {
			break
		}
		passed := r.funcsOf(each.fn, r.funcArgument(each.fn, each.call, key.param), false, true, map[any]bool{})
		held = !passed.unread
		for _, param := range passed.params {
			held = held && r.attributable(paramKey{each.fn, param}, seen)
		}
		for _, other := range append(slices.Clone(passed.held), passed.captured...) {
			held = held && r.attributable(other, seen)
		}
	}
	if len(seen) == 1 {
		r.attributed[key] = held
	}
	delete(seen, key)
	return held
}

// funcArguments is the index of each argument of c, a call of n's, that is a func value, and of
// none for an at-call, which names its rule and does not run it, and for a call of a function
// declared outside the module, whose callbacks the walk enters only as the call's site lists them
// (CallSite.Passed).
func (r *reader) funcArguments(n *node, c *call) []int {
	var indexes []int
	switch {
	case c.atCall || r.outsideCall(n, c):
		return nil
	case n.api:
		if c.expr == nil {
			return nil
		}
		for index, argument := range c.expr.Args {
			if _, isFunc := r.pass.TypesInfo.TypeOf(argument).Underlying().(*types.Signature); isFunc {
				indexes = append(indexes, index)
			}
		}
	case c.site != nil:
		for _, each := range c.site.Call.Funcs {
			indexes = append(indexes, each.Index)
		}
	}
	return indexes
}

// outsideCall reports whether c, a call of n's, calls a function or a method declared outside the
// module.
func (r *reader) outsideCall(n *node, c *call) bool {
	if n.api && c.called != nil {
		return c.called.Pkg() == nil || !report.InModule(c.called.Pkg().Path())
	}
	return c.site != nil && c.site.Callee.Path != "" && !report.InModule(c.site.Callee.Path)
}

// inProduction reports whether n is a function of a package the production closure holds
// (productionPath). A function of a package only test files import runs on no route.
func (r *reader) inProduction(n *node) bool {
	return n.api || n.fn == nil || r.productionPath(n.fn.Package.Path)
}

// productionPath reports whether the package at path is one the pass's package, or a package it
// imports from its non-test files in turn, is.
func (r *reader) productionPath(path string) bool {
	if r.production == nil {
		r.production = map[string]bool{}
		queue := []string{r.pass.Pkg.Path()}
		for len(queue) > 0 {
			path := queue[0]
			queue = queue[1:]
			if r.production[path] {
				continue
			}
			r.production[path] = true
			if pkg := r.prog.Package(path); pkg != nil {
				for _, imported := range pkg.Imports {
					queue = append(queue, imported.Path)
				}
			}
		}
	}
	return r.production[path]
}

// declaringOf is each function whose body holds n, a function literal, innermost first: a walk stop
// of one covers n, which a walk can reach through a func value without running the stopped
// function itself.
func (r *reader) declaringOf(n *node) []*node {
	var held []*node
	switch {
	case n.api:
		for each := n.declaring; each != nil; each = each.declaring {
			held = append(held, each)
		}
	case n.fn != nil:
		for fn := n.fn.Declaring; fn != nil; fn = fn.Declaring {
			if each := r.nodes[fn]; each != nil {
				held = append(held, each)
			}
		}
	}
	return held
}

// convertedBy is each module type the declared function that holds n converts to an interface
// (program.Converted), where that function is of the production closure.
func (r *reader) convertedBy(n *node) []string {
	top := n
	for top.declaring != nil {
		top = top.declaring
	}
	fn := top.fn
	for fn != nil && fn.Declaring != nil {
		fn = fn.Declaring
	}
	if fn == nil || !r.productionPath(fn.Package.Path) {
		return nil
	}
	return r.converted[fn]
}

// readImplements keeps, of c's callees, those of a package of the production closure, and, for a
// call of a method of an interface declared outside the module, the production types each callee
// implements it for (call.implements); a callee no such type implements it for is dropped.
func (r *reader) readImplements(c *call) {
	c.callees = slices.DeleteFunc(c.callees, func(callee *node) bool { return !r.inProduction(callee) })
	if !outsideInterfaceCall(c.site) {
		return
	}
	c.implements = map[*node][]string{}
	c.callees = slices.DeleteFunc(c.callees, func(callee *node) bool {
		kept, ok := r.implementing(c.site, callee.fn)
		if !ok {
			return false
		}
		c.implements[callee] = kept
		return len(kept) == 0
	})
}

// outsideInterfaceCall reports whether site is a call of a method of an interface declared outside
// the module that types of the closure implement.
func outsideInterfaceCall(site *program.CallSite) bool {
	return site != nil && len(site.Implementers) > 0 && site.Callee.Path != "" && !report.InModule(site.Callee.Path)
}

// implementing is, for site, an outsideInterfaceCall, the production types fn implements its method
// for, and false where fn is no method that implements it.
func (r *reader) implementing(site *program.CallSite, fn *program.Func) ([]string, bool) {
	types, ok := site.Implementers[fn]
	if fn == nil || !ok {
		return nil, false
	}
	var kept []string
	for _, key := range types {
		if r.productionPath(key[:strings.LastIndex(key, ".")]) {
			kept = append(kept, key)
		}
	}
	return kept, true
}

// throughValue is the func value c, a call of n's, runs through, read from n's syntax in package
// api and from the call's summary (program.Call.Through) in any other; ok is false for a call of
// a function or a method.
func (r *reader) throughValue(n *node, c *call) (value, bool) {
	through := value{kind: program.ReadEither}
	switch {
	case n.api:
		if c.expr == nil || c.called != nil {
			return value{}, false
		}
		fun, ok := r.pass.TypesInfo.Types[c.expr.Fun]
		if !ok || !fun.IsValue() || fun.IsBuiltin() {
			return value{}, false
		}
		if _, isFunc := fun.Type.Underlying().(*types.Signature); !isFunc {
			return value{}, false
		}
		for _, origin := range r.sinkOf(n).FuncOrigins(c.expr.Fun) {
			through.of = append(through.of, r.origin(n, origin))
		}
	case c.site != nil && len(c.site.Call.Through) > 0:
		for _, read := range c.site.Call.Through {
			through.of = append(through.of, r.read(n, read))
		}
	default:
		return value{}, false
	}
	return through, true
}
