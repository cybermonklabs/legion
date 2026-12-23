package capabilitycensus

import (
	"go/types"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// funcs is what a func value can be: the functions it names, the parameters of the function it is
// read in that hold it (for a call's path to follow, funcsOf), with hold the parameters of other
// functions that hold it, a captured one (captured) or one written into a variable or a field
// (held), and the functions a variable or a field that such a parameter writes names, each a
// function every walk follows by its name (free, among fns), inert where it can be a value that
// calls nothing the census reads (nil, a function the census holds none of, the result of a call
// outside the module, a test seam Census.Seams names), unkept each such function the census holds
// none of by its Ref ("<path>.<name>": one outside the module, one whose call answers the value, or
// one of the module that Package.Unkept or Package.Idle lists), which the walk of the capability
// route's writes judges, seams each variable or field it can be that only test code sets and
// Census.Seams does not name, and unread where it can be a value the census cannot follow, with
// reasons each why the census can name.
type funcs struct {
	fns      []*node
	params   []int
	held     []paramKey
	captured []paramKey
	free     []*node
	seams    []string
	unkept   []string
	reasons  []string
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
	for _, fn := range more.free {
		if !slices.Contains(f.free, fn) {
			f.free = append(f.free, fn)
		}
	}
	for _, name := range more.seams {
		if !slices.Contains(f.seams, name) {
			f.seams = append(f.seams, name)
		}
	}
	for _, name := range more.unkept {
		if !slices.Contains(f.unkept, name) {
			f.unkept = append(f.unkept, name)
		}
	}
	for _, reason := range more.reasons {
		if !slices.Contains(f.reasons, reason) {
			f.reasons = append(f.reasons, reason)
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
// function literal or a named function, an interface's method value as the methods of the
// production closure it can run (methodFuncs); nil and a function the census holds none of
// (program.ReadInert), which call none it reads (inert); the result of a call outside the module
// (program.ReadOutside, a context's cancel function), which runs that code, inert, and what it can
// run of the module through the call's arguments (passedFuncs), and, for a call of a method of an
// interface declared outside the module, what each type of the production closure that implements
// the method returns there (outsideMethodRuns); the result of a call, followed
// into the returns of each function the call runs, a parameter of that function read at the call;
// a parameter of n, or an element of its variadic one, kept for the call's path to follow, or,
// with sites, followed into its arguments at every call of n (paramFuncs, paramArgument); a
// capture, read as the variable in the function that declares it, whose parameters are followed
// at every call of that function; a value a variable or a field holds, through the functions and
// the parameters the program writes there (storedFuncs). With hold, a parameter of the function
// that declares a capture (captured), and one written into a variable or a field (held), is kept
// for the walk to read at the calls that pass it. Any other value is unread.
func (r *reader) funcsOf(n *node, v value, sites, hold bool, seen map[any]bool) funcs {
	switch v.kind {
	case program.ReadFunc:
		if v.target == nil {
			return methodFuncs(v)
		}
		return funcs{fns: []*node{v.target}}
	case program.ReadNil, program.ReadInert, program.ReadOutside:
		all := funcs{inert: true}
		if v.kind != program.ReadNil && v.name != "" {
			all.unkept = []string{v.name}
		}
		for _, each := range v.of {
			all.add(r.passedFuncs(n, each, "argument "+strconv.Itoa(each.number)+" of the call of "+v.name+" that gives it", sites, hold, seen))
		}
		if v.kind == program.ReadOutside && v.call != nil {
			all.add(r.outsideMethodRuns(n, v.call, v.result, sites, hold, seen))
		}
		return all
	case program.ReadEither:
		var all funcs
		for _, each := range v.of {
			all.add(r.funcsOf(n, each, sites, hold, seen))
		}
		return all
	case program.ReadParam, program.ReadVariadic:
		if !sites {
			return funcs{params: []int{v.number}}
		}
		return r.paramFuncs(n, v.number, seen)
	case program.ReadResult:
		return r.resultFuncs(n, v, sites, hold, seen)
	case program.ReadFuncCall:
		return r.funcCallFuncs(n, v, sites, hold, seen)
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
// value the returns of each function the call runs give (returnedFuncs), where the call of a
// function or a concrete method that the program resolves to nothing runs the function its syntax
// names, as the summary keeps it (staticCallee). A call of a method of an interface that a type
// outside the module can be the value of, and a call of a function the census does not hold, is
// unread.
func (r *reader) resultFuncs(n *node, v value, sites, hold bool, seen map[any]bool) funcs {
	if strings.HasPrefix(v.name, program.InterfaceResult) && (v.call == nil || r.outsideInterface(strings.TrimPrefix(v.name, program.InterfaceResult))) {
		return funcs{unread: true}
	}
	callees := r.followed(v.call)
	if len(callees) == 0 {
		callees = r.staticCallee(v.call)
	}
	if len(callees) == 0 {
		return funcs{unread: true}
	}
	return r.returnedFuncs(n, v.call, v.number, callees, sites, hold, seen)
}

// staticCallee is the function or the concrete method c, a call of package api's syntax, names, as
// the summary of its package keeps it (a method of a generic type among them, which the program
// resolves no call of); nil for any other call.
func (r *reader) staticCallee(c *call) []*node {
	if c == nil || c.called == nil || c.called.Pkg() == nil || !report.InModule(c.called.Pkg().Path()) {
		return nil
	}
	if recv := c.called.Signature().Recv(); recv != nil && types.IsInterface(recv.Type()) {
		return nil
	}
	if callee := r.nodeOf(c.called); callee != nil && callee.fn != nil {
		return []*node{callee}
	}
	return nil
}

// funcCallFuncs is what result v.result of v.call, a call of n's through a func value (v.of,
// program.ReadFuncCall), can be as a func value: what each function the func value names returns
// there (returnedFuncs), the func value a parameter of n among them, read as what each call of n
// passes there (paramFuncs), and a value that calls nothing where the func value can be one that
// calls nothing (a test seam Census.Seams names among them). Where the func value can be a
// function outside the module, its result runs that code too, and what it can run of the module
// through the call's arguments (callArguments). It is unread where the func value can be held or
// captured, or a parameter some call of n passes a value the census cannot follow.
func (r *reader) funcCallFuncs(n *node, v value, sites, hold bool, seen map[any]bool) funcs {
	called := r.callFuncs(n, v)
	if called.unread || len(called.held)+len(called.captured)+len(called.seams) > 0 || v.call == nil {
		return funcs{unread: true, reasons: called.reasons}
	}
	fns := slices.Clone(called.fns)
	for _, param := range called.params {
		passed := r.paramFuncs(n, param, seen)
		if passed.unread || len(passed.params)+len(passed.held)+len(passed.captured)+len(passed.seams) > 0 {
			return funcs{unread: true, reasons: passed.reasons}
		}
		fns = append(fns, passed.fns...)
		called.inert = called.inert || passed.inert
		called.unkept = append(called.unkept, passed.unkept...)
	}
	all := r.returnedFuncs(n, v.call, v.result, fns, sites, hold, seen)
	all.inert = all.inert || called.inert
	if outside := slices.DeleteFunc(slices.Clone(called.unkept), report.InModule); len(outside) > 0 {
		all.add(r.callArguments(n, v.call, strings.Join(outside, " or "), sites, hold, seen))
	}
	return all
}

// callArguments is what c, a call of n's through a func value that can be outside, a function
// outside the module, can run of the module through its arguments, where outside runs it: what
// each argument whose value can run code of the module can run (program.Call.Arguments, read from
// package api's syntax in package api; passedFuncs). It is unread where the census reads no
// arguments of c.
func (r *reader) callArguments(n *node, c *call, outside string, sites, hold bool, seen map[any]bool) funcs {
	var arguments []value
	switch {
	case n.api && c.expr != nil:
		for _, origin := range r.sinkOf(n).Passed(c.expr) {
			arguments = append(arguments, r.origin(n, origin))
		}
	case n.fn != nil && c.site != nil:
		for _, read := range c.site.Call.Arguments {
			arguments = append(arguments, r.read(n, read))
		}
	default:
		return funcs{unread: true, reasons: []string{"the census reads no argument of the call of " + outside + " that gives it"}}
	}
	var all funcs
	for _, each := range arguments {
		all.add(r.passedFuncs(n, each, "argument "+strconv.Itoa(each.number)+" of the call of "+outside+" that gives it", sites, hold, seen))
	}
	return all
}

// passedFuncs is what argument, one a call that runs a function outside the module is given
// (program.ReadArgument), can run of the module where that code runs it: one of a func type, the
// func value it is (funcsOf), and one of an interface type or of a named type of the module with
// methods, the methods it can run (value.methods), each function of either one every walk follows
// by its name. It is unread, naming the argument by about, where the census cannot follow the func
// value or list those methods.
func (r *reader) passedFuncs(n *node, argument value, about string, sites, hold bool, seen map[any]bool) funcs {
	got := funcs{fns: slices.Clone(argument.methods), free: slices.Clone(argument.methods)}
	if argument.why != "" {
		got.unread = true
		got.reasons = []string{about + " is a " + argument.why}
	}
	if len(argument.of) > 0 {
		held := r.funcsOf(n, value{kind: program.ReadEither, of: argument.of}, sites, hold, seen)
		held.free = append(held.free, held.fns...)
		if held.unread && len(held.reasons) == 0 {
			held.reasons = []string{about + " is a func value the census cannot follow"}
		}
		got.add(held)
	}
	return got
}

// methodFuncs is what v, an interface's method value (a program.ReadFunc with no target), can
// be: the method of each type of the production closure that implements it (value.methods), each
// a function every walk follows by its name, and a type outside the module's, which runs nothing
// the census reads (inert). It is unread where the census cannot list those methods.
func methodFuncs(v value) funcs {
	got := funcs{fns: slices.Clone(v.methods), free: slices.Clone(v.methods), inert: true}
	if v.why != "" {
		got.unread = true
		got.reasons = []string{"it can be a method value of " + v.why}
	}
	return got
}

// returnedFuncs is what result index of c, a call of n's that runs callees, can be as a func
// value: each func value the returns of each callee give, where a parameter of the callee is read
// at the call. A callee a walk stop holds is unread.
func (r *reader) returnedFuncs(n *node, c *call, index int, callees []*node, sites, hold bool, seen map[any]bool) funcs {
	key := followKey{call: c, result: index}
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
		for _, from := range r.funcReturnsOf(callee, index) {
			got := r.funcsOf(callee, from, false, hold, seen)
			all.add(funcs{fns: got.fns, held: got.held, captured: got.captured, free: got.free, inert: got.inert, unread: got.unread, reasons: got.reasons})
			for _, param := range got.params {
				all.add(r.funcsOf(n, r.paramArgument(n, c, callee, param, param), sites, hold, seen))
			}
		}
	}
	return all
}

// paramFuncs is what parameter param of n (-1 its receiver) can be as a func value at every call
// of n the program holds. A function literal its holder passes to a function outside the module
// that hands it that parameter is read by Census.Callbacks (callbackFuncs), and any other literal
// at each run of it its holder's summary follows (literalParamFuncs). It is unread where n is a
// function its program takes as a value, whose calls through the value the census cannot list,
// and where the program holds no call of n; nothing where no run of the program reaches n at all
// (neverRuns).
func (r *reader) paramFuncs(n *node, param int, seen map[any]bool) funcs {
	key := paramKey{n, param}
	if seen[key] {
		return funcs{}
	}
	seen[key] = true
	defer delete(seen, key)
	if fns, ok := r.callbackFuncs(n, param); ok {
		return fns
	}
	if n.literal() {
		return r.literalParamFuncs(n, param, seen)
	}
	if r.takenAsValue(n) {
		return funcs{unread: true}
	}
	if r.neverRuns(n) {
		return funcs{}
	}
	callers := r.callersOf(n)
	if len(callers) == 0 {
		return funcs{unread: true}
	}
	var all funcs
	for _, each := range callers {
		all.add(r.funcsOf(each.fn, r.paramArgument(each.fn, each.call, n, param, param), true, false, seen))
	}
	return all
}

// literalParamFuncs is what parameter param of n, a function literal of a package besides api, can
// be as a func value, read from how the function whose own body holds it uses it (valueParamFuncs);
// unread for a literal of package api and of a package-level declaration.
func (r *reader) literalParamFuncs(n *node, param int, seen map[any]bool) funcs {
	if n.fn == nil || n.fn.Within == nil {
		return funcs{unread: true}
	}
	holder := r.nodes[n.fn.Within]
	if holder == nil || holder.fn == nil {
		return funcs{unread: true}
	}
	return r.valueParamFuncs(n, holder, n.fn.Function.Value, param, seen)
}

// valueParamFuncs is what parameter param of n, a function literal, is given at each run of the
// value holder's body makes of it, which use says how the body uses (program.ValueUse): what each
// call of it passes there, a range statement's call the loop body as its yield; what each call
// through the parameter of a function it is handed to passes there (handedParamFuncs); and, where
// holder returns it, what each call of holder the program holds gives there through how its caller
// uses the result (program.Function.Results). It is unread where use is not every use of the
// value, where holder returns it and is a literal or a function its program takes as a value, or
// no call of the program runs holder, and where a call it is handed to runs no function the census
// holds.
func (r *reader) valueParamFuncs(n, holder *node, use program.ValueUse, param int, seen map[any]bool) funcs {
	if !use.Followed {
		return funcs{unread: true}
	}
	var all funcs
	for _, index := range use.Calls {
		c := callbackCall(holder, index)
		if c == nil {
			return funcs{unread: true}
		}
		all.add(r.funcsOf(holder, r.paramArgument(holder, c, n, param, param), true, false, seen))
	}
	for _, hand := range use.Hands {
		c := callbackCall(holder, hand.Call)
		if c == nil || len(r.runs(c)) == 0 {
			return funcs{unread: true}
		}
		for _, callee := range r.runs(c) {
			all.add(r.handedParamFuncs(n, callee, hand.Arg-r.receiverShift(edge{caller: holder, call: c, callee: callee}), param, seen))
		}
	}
	if len(use.Returns) == 0 {
		return all
	}
	callers := r.callersOf(holder)
	if holder.literal() || r.takenAsValue(holder) || len(callers) == 0 {
		return funcs{unread: true}
	}
	for _, result := range use.Returns {
		for _, each := range callers {
			key := resultKey{call: each.call, result: result, lit: n, param: param}
			if seen[key] {
				continue
			}
			seen[key] = true
			got := funcs{unread: true}
			if used, ok := resultUseOf(each, result); ok {
				got = r.valueParamFuncs(n, each.fn, used, param, seen)
			}
			delete(seen, key)
			all.add(got)
		}
	}
	return all
}

// resultKey is a result of a call whose use a reading of parameter param of the literal lit
// follows (valueParamFuncs).
type resultKey struct {
	call          *call
	result, param int
	lit           *node
}

// resultUseOf is how each's function uses result of its call (program.Function.Results); false
// where its summary keeps none, a function of package api among them.
func resultUseOf(each caller, result int) (program.ValueUse, bool) {
	if each.fn.fn == nil || each.call.site == nil {
		return program.ValueUse{}, false
	}
	index := slices.Index(each.fn.fn.Calls, each.call.site)
	for _, used := range each.fn.fn.Function.Results {
		if used.Call == index && used.Result == result {
			return used.Use, true
		}
	}
	return program.ValueUse{}, false
}

// literalHand is a parameter of a function a reading of parameter param of the literal lit follows
// the literal into (handedParamFuncs).
type literalHand struct {
	callee, lit   *node
	handed, param int
}

// handedParamFuncs is what parameter param of n, a function literal callee is handed as its
// parameter handed, is given by each call through that parameter, and through each parameter it
// hands it on to in turn, as callee's summary reads them (program.ParameterUse); unread where that
// summary keeps no reading of every use of the parameter, a variadic one's and a literal's among
// them.
func (r *reader) handedParamFuncs(n, callee *node, handed, param int, seen map[any]bool) funcs {
	key := literalHand{callee: callee, lit: n, handed: handed, param: param}
	if seen[key] {
		return funcs{}
	}
	seen[key] = true
	defer delete(seen, key)
	if callee.fn == nil {
		return funcs{unread: true}
	}
	for _, use := range callee.fn.Function.Uses {
		if use.Param != handed {
			continue
		}
		if !use.Followed {
			return funcs{unread: true}
		}
		var all funcs
		for _, index := range use.Calls {
			c := callbackCall(callee, index)
			if c == nil {
				return funcs{unread: true}
			}
			all.add(r.funcsOf(callee, r.paramArgument(callee, c, n, param, param), true, false, seen))
		}
		for _, hand := range use.Hands {
			c := callbackCall(callee, hand.Call)
			if c == nil || len(r.runs(c)) == 0 {
				return funcs{unread: true}
			}
			for _, next := range r.runs(c) {
				all.add(r.handedParamFuncs(n, next, hand.Arg-r.receiverShift(edge{caller: callee, call: c, callee: next}), param, seen))
			}
		}
		return all
	}
	return funcs{unread: true}
}

// storedFuncs is what the variable or field key holds as a func value, or as the elements of a
// slice, an array or a map of them at any depth: each function the program writes there, each
// parameter it writes there, followed at every call of its function, or, with hold, kept (held),
// each result of a call it writes there, followed into the returns of what the call runs
// (resultFuncs, and funcCallFuncs for a call through a func value), what each variable or field it
// copies there holds (program.StoredCopies), and what each argument of a call outside the module
// whose result it writes there can run of the module (program.StoredPassed, passedFuncs); inert
// where a write stores a value that calls nothing the census reads (program.StoredInert). With
// hold, every function the key holds is free, every one any store of it names: a walk, a judge's
// and a pin walk among them, follows each by its name (shapeOf); but a map's only where a parameter
// writes it, since a read of an element finds the one a key names, which the census does not read
// (program.Store.Map). A key no non-test file writes, and one only a setter no call of the
// production closure runs writes (its function's parameter), is a test seam: a call from a package
// only tests import, as a test helper is, runs on no route (inProduction). One Census.Seams names
// calls nothing, and one it does not name is reported (funcs.seams). A key Census.Seams names that
// a non-test file writes anything else, or that a setter a call of the production closure runs
// writes, is reported too (seamStored, seamSetters). A key Census.DepsFields names, a
// field main wires in, calls nothing where no non-test file of the closure writes it, and
// otherwise holds what the closure writes there (mainMet either way): main's own writes are pinned
// (Census.MainHashes), so a closure write of a value the census cannot follow still reports. A
// context's value under a key type (program.ContextKeySuffix) holds what every context.WithValue
// of that key the program holds stores, and is unread where none does. It is unread where a write
// stores any other value, takes the key's address or writes its element type through another
// slice, and where a function written there is one the census does not hold.
func (r *reader) storedFuncs(key string, hold bool, seen map[any]bool) funcs {
	if seen[storedKey(key)] {
		return funcs{}
	}
	seen[storedKey(key)] = true
	defer delete(seen, storedKey(key))
	name := r.storedName(key)
	if _, batch := r.batchCallbacks[name]; batch {
		r.batchMet[name] = true
		if hold {
			// A walk meets each callback of its own batch where the queue call that stores it runs;
			// what every other batch stores there runs in no batch this call closes.
			return funcs{inert: true}
		}
	}
	_, seam := r.seams[name]
	if seam {
		r.seamsMet[name] = true
	}
	_, wired := r.mainWired[name]
	wired = wired && !strings.HasPrefix(name, r.pass.Pkg.Name()+"."+depsType+".")
	fns, params, open, written := r.prog.StoredIn(key)
	if wired {
		r.mainMet[name] = true
	}
	switch {
	case wired && !written:
		return funcs{inert: true}
	case !written && seam:
		return funcs{inert: true}
	case !written && strings.HasSuffix(key, program.ContextKeySuffix):
		return funcs{unread: true}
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
	for _, ref := range r.prog.StoredRefs(key) {
		all.unkept = append(all.unkept, ref.Path+"."+ref.Name)
	}
	for _, fn := range fns {
		if each := r.nodes[fn]; each != nil {
			all.add(funcs{fns: []*node{each}})
		} else {
			all.unread = true
		}
	}
	for _, each := range params {
		holder := r.nodes[each.Func]
		testOnly := holder != nil && !r.takenAsValue(holder) &&
			!slices.ContainsFunc(r.callersOf(holder), func(c caller) bool { return r.inProduction(c.fn) })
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
		if through, ok := r.throughValue(holder, held); ok {
			all.add(r.funcCallFuncs(holder, value{kind: program.ReadFuncCall, call: held, result: each.Result, of: through.of}, true, hold, seen))
			continue
		}
		all.add(r.resultFuncs(holder, value{kind: program.ReadResult, call: held, number: each.Result}, true, hold, seen))
	}
	for _, each := range r.prog.StoredPassed(key) {
		methods, why := r.passedRead(each.Package, each.Read)
		all.add(r.passedFuncs(nil, value{kind: program.ReadArgument, number: each.Read.Value, methods: methods, why: why},
			"argument "+strconv.Itoa(each.Read.Value)+" of the call outside the module whose result "+name+" holds", true, hold, seen))
	}
	if hold && (len(params) > 0 || !r.prog.StoredMap(key)) {
		all.add(funcs{free: slices.Clone(all.fns)})
	}
	return all
}

// callbackFuncs is what parameter param of n can be where n is a function literal its holder
// passes to a function outside the module whose entry of Census.Callbacks names that argument and
// that parameter: the functions the entry names; ok is false for any other n or parameter.
func (r *reader) callbackFuncs(n *node, param int) (funcs, bool) {
	if n.fn == nil || n.fn.Declaring == nil {
		return funcs{}, false
	}
	holder := n.fn.Within
	if holder == nil {
		holder = n.fn.Declaring
	}
	h := r.nodes[holder]
	if h == nil {
		return funcs{}, false
	}
	for _, c := range h.calls {
		entry, ok := r.callbacks[outsideCallee(c)]
		if !ok || entry.Param != param || !r.passes(h, c, entry.Arg, n) {
			continue
		}
		var all funcs
		for _, name := range entry.Runs {
			all.fns = append(all.fns, r.named[name]...)
		}
		return all, true
	}
	return funcs{}, false
}

// outsideCallee is the function outside the module c calls, as Census.Callbacks names it
// ("<import path>.<name>", a method as "<type>.<method>"); "" for a call of the module's own.
func outsideCallee(c *call) string {
	switch {
	case c.site != nil && c.site.Callee.Path != "":
		if report.InModule(c.site.Callee.Path) {
			return ""
		}
		return c.site.Callee.Path + "." + c.site.Callee.Name
	case c.called != nil && c.called.Pkg() != nil && !report.InModule(c.called.Pkg().Path()):
		name := c.called.Name()
		if recv := c.called.Signature().Recv(); recv != nil {
			if named := namedOf(recv.Type()); named != nil {
				name = named.Obj().Name() + "." + name
			}
		}
		return c.called.Pkg().Path() + "." + name
	}
	return ""
}

// passes reports whether c, a call of h's, passes the function literal n as its argument index.
func (r *reader) passes(h *node, c *call, index int, n *node) bool {
	v := r.funcArgument(h, c, index)
	return v.target == n || slices.ContainsFunc(v.of, func(each value) bool { return each.kind == program.ReadFunc && each.target == n })
}

// funcArgument is where the argument index of c, a call of n's, comes from as a func value, index
// -1 its receiver, the elements of a slice c spreads at index: read from n's syntax in package
// api, and from the call's func arguments (program.Call.Funcs) in any other package. A wrap call
// of routeLayers' loop passes the next layer, which every walk enters from the route table
// (readLayers), so it brings no function, and a range statement's call (rangeCall) the loop body,
// whose calls are n's own, so it calls nothing besides.
func (r *reader) funcArgument(n *node, c *call, index int) value {
	unread := value{kind: program.ReadUnread, name: "argument the census reads nothing of"}
	switch {
	case c == nil:
		return unread
	case r.layerTable.calls[c].runs == "wrap":
		return value{kind: program.ReadNil}
	case n.api && c.expr != nil && r.rangeOf[c.expr] != nil:
		if index != 0 {
			return unread
		}
		return value{kind: program.ReadInert}
	case n.api:
		if c.expr == nil {
			return unread
		}
		var origins []program.Origin
		switch {
		case index < 0:
			receiver := program.FuncReceiver(r.pass.TypesInfo, c.expr)
			if receiver == nil {
				return unread
			}
			origins = r.sinkOf(n).FuncOrigins(receiver)
		case index == len(c.expr.Args)-1 && c.expr.Ellipsis.IsValid():
			origins = r.sinkOf(n).SpreadFuncs(c.expr.Args[index])
		case index < len(c.expr.Args):
			origins = r.sinkOf(n).FuncOrigins(c.expr.Args[index])
		default:
			return unread
		}
		v := value{kind: program.ReadEither}
		for _, origin := range origins {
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

// paramArgument is what c, a call of n's that runs callee, passes callee's parameter param, at
// argument index at, as a func value: that argument, or, for callee's variadic parameter, each
// argument from at on, a spread slice's elements among them, and nil where it gives none.
func (r *reader) paramArgument(n *node, c *call, callee *node, param, at int) value {
	if param < 0 || param != r.variadic(callee) {
		return r.funcArgument(n, c, at)
	}
	arity := r.callArity(n, c)
	if arity < 0 {
		return value{kind: program.ReadUnread, name: "argument the census reads nothing of"}
	}
	if at >= arity {
		return value{kind: program.ReadNil}
	}
	v := value{kind: program.ReadEither}
	for index := at; index < arity; index++ {
		v.of = append(v.of, r.funcArgument(n, c, index))
	}
	return v
}

// callArity is how many arguments c, a call of n's, passes, -1 where the census reads none of it.
func (r *reader) callArity(n *node, c *call) int {
	switch {
	case c == nil:
		return -1
	case n.api && c.expr != nil:
		if r.rangeOf[c.expr] != nil {
			return 1
		}
		return len(c.expr.Args)
	case !n.api && c.site != nil:
		return c.site.Call.Arity
	}
	return -1
}

// variadic is the index of n's variadic parameter, -1 where it has none.
func (r *reader) variadic(n *node) int {
	var signature *types.Signature
	switch {
	case n.object != nil:
		signature = n.object.Signature()
	case n.lit != nil:
		signature, _ = r.pass.TypesInfo.TypeOf(n.lit).(*types.Signature)
	case n.fn != nil:
		return n.fn.Function.Variadic - 1
	}
	if signature == nil || !signature.Variadic() {
		return -1
	}
	return signature.Params().Len() - 1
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

// captured is variable, a capture of n, a function literal of package api, read in the function of
// package api that declares it: as a func value (program.Sink.Captured), with elements as the
// elements it holds (program.Sink.CapturedElements), or as an error (program.Sink.CapturedError),
// by its type; unread where no function of package api declares it, or where that function cannot
// read it there.
func (r *reader) captured(n *node, variable *types.Var, elements bool) value {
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
	sink := r.sinkOf(frame)
	var origins []program.Origin
	var ok bool
	switch _, isFunc := variable.Type().Underlying().(*types.Signature); {
	case elements:
		origins, ok = sink.CapturedElements(variable, n.lit.Pos())
	case isFunc:
		origins, ok = sink.Captured(variable, n.lit.Pos())
	default:
		origins, ok = sink.CapturedError(variable)
	}
	if !ok {
		return unread
	}
	v := value{kind: program.ReadCapture, frame: frame}
	for _, origin := range origins {
		v.of = append(v.of, r.origin(frame, origin))
	}
	return v
}
