package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"math"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// The follow: each origin an error or a code read in one function comes from, through the closed
// set of the sink's rule, into the returns of each call it is a result of, to each argument a
// parameter of its function is given at a call, and to the row of a pgx read's Scan.

// followKey is a call followed into, or a function a func value names, and the result it is
// followed for; or a field followed into its writes.
type followKey struct {
	call   *call
	fn     *node
	result int
	field  *types.Var
}

// follow is each origin v, read in n, comes from, followed into each static call of the module it
// is a result of: each of the callee's returns, a parameter of the callee read at the call
// (mapAt). The follow ends at a walk stop, whose list holds what it returns, and runs on through a
// route stop with the routes it is stopped on cut. A call followed again along the same path adds
// nothing. A function a pgx collector, or a function program's callbackErrors names, calls back is
// followed into its returns (passedReturns), and a hook of a call of a method program's hookErrors
// names into the returns of the functions its receiver holds there (CallSite.Hooks). An
// error read off a field is followed into the values the field is written with (fieldLeaves). An
// error a function literal captures is followed into the values the function that declares it
// gives it (captured): a call there of that function's func parameter is a call of each function
// a call of it passes (paramFuncs), and any other parameter of that function among them is unread,
// since the literal can run apart from that function's call. A built error whose Unwrap and Is the
// summary read (program's Value 1) is followed into what they match, besides itself.
func (r *reader) follow(n *node, v value, seen map[followKey]bool) []value {
	switch v.kind {
	case program.ReadField:
		if v.field != nil {
			return r.fieldLeaves(n, v, seen)
		}
	case program.ReadEither:
		var leaves []value
		for _, each := range v.of {
			each.ended, each.cut = each.ended || v.ended, unionRoutes(each.cut, v.cut)
			leaves = append(leaves, r.follow(n, each, seen)...)
		}
		return leaves
	case program.ReadCapture:
		var leaves []value
		for _, each := range v.of {
			each.ended, each.cut = each.ended || v.ended, unionRoutes(each.cut, v.cut)
			for _, got := range r.follow(v.frame, each, seen) {
				switch {
				case got.kind == program.ReadParamCall:
					// A call of the frame's func parameter is a call of each function a call of the
					// frame passes there, read where the literal makes the call (value.runs).
					all := r.paramFuncs(v.frame, got.number, map[any]bool{})
					if all.unread {
						leaves = append(leaves, value{kind: program.ReadUnread, name: "parameter a function literal captures", in: v.frame, cut: got.cut})
					}
					if got.runs != nil {
						leaves = append(leaves, r.calledReturns(got.runner, got.runs, all.fns, got, seen)...)
						continue
					}
					leaves = append(leaves, r.calledReturns(v.frame, nil, all.fns, got, seen)...)
					continue
				case got.forwarding():
					got = value{kind: program.ReadUnread, name: "parameter a function literal captures", in: v.frame, cut: got.cut}
				}
				leaves = append(leaves, got)
			}
		}
		return leaves
	case program.ReadBuilt:
		if v.number == 1 {
			leaves := []value{r.endLeaf(r.leaf(n, value{kind: program.ReadBuilt, name: v.name, number: 1, ended: v.ended, cut: v.cut}))}
			for _, each := range v.of {
				each.ended, each.cut = each.ended || v.ended, unionRoutes(each.cut, v.cut)
				leaves = append(leaves, r.follow(n, each, seen)...)
			}
			return leaves
		}
	case program.ReadCallback:
		return r.passedReturns(n, v.call, v.number, v, seen)
	case program.ReadHook:
		if v.call == nil || v.call.site == nil {
			return []value{r.leaf(n, value{kind: program.ReadUnread, name: "hook of a call the summary keeps none of", ended: v.ended, cut: v.cut})}
		}
		hook := v.call.site.Hooks[v.number]
		unread := hook.Open
		var fns []*node
		for _, fn := range hook.Funcs {
			if each := r.nodes[fn]; each != nil {
				fns = append(fns, each)
			} else {
				unread = true
			}
		}
		var leaves []value
		if unread {
			leaves = append(leaves, r.leaf(n, value{kind: program.ReadUnread, name: "hook of " + v.call.site.Name + " the census cannot read", ended: v.ended, cut: v.cut}))
		}
		v.result = hook.Result
		return append(leaves, r.calledReturns(n, nil, fns, v, seen)...)
	case program.ReadFuncCall:
		all := r.callFuncs(n, v)
		var leaves []value
		if all.unread {
			leaves = append(leaves, r.leaf(n, value{kind: program.ReadUnread, name: v.name, ended: v.ended, cut: v.cut}))
		}
		for _, param := range all.params {
			leaves = append(leaves, r.leaf(n, value{kind: program.ReadParamCall, number: param, result: v.result, ended: v.ended, cut: v.cut, runner: n, runs: v.call}))
		}
		return append(leaves, r.calledReturns(n, v.call, all.fns, v, seen)...)
	case program.ReadResult:
		if strings.HasPrefix(v.name, program.InterfaceResult) && (v.call == nil || r.outsideInterface(strings.TrimPrefix(v.name, program.InterfaceResult))) {
			unread := v.of[0]
			unread.ended, unread.cut = v.ended, v.cut
			return []value{r.leaf(n, unread)}
		}
		callees := r.followed(v.call)
		if len(callees) == 0 {
			name := "call of no function the census holds"
			if v.call != nil && v.call.expr != nil {
				// A function of the module the summary of its package keeps none of, read from package
				// api's syntax, is the unread call the summary names in any other package.
				name = "call " + types.ExprString(v.call.expr.Fun)
			}
			return []value{r.leaf(n, value{kind: program.ReadUnread, name: name, cut: v.cut})}
		}
		key := followKey{call: v.call, result: v.number}
		if seen[key] {
			return nil
		}
		seen[key] = true
		defer delete(seen, key)
		var leaves []value
		for _, callee := range callees {
			if r.walkStopped[callee.name] {
				continue
			}
			// A function the call only passes is run where its callee calls the parameter it is
			// given, whose leaf reads its parameters there (value.runs); outside the module, by
			// code the census does not read.
			passed := !slices.Contains(r.runs(v.call), callee)
			cut := unionRoutes(v.cut, r.routeStopped[callee.name])
			for _, leaf := range r.returnLeaves(callee, v.number) {
				leaf.ended, leaf.cut = leaf.ended || v.ended, unionRoutes(leaf.cut, cut)
				switch {
				case leaf.forwarding() && !passed:
					leaves = append(leaves, r.mapHeld(n, v, leaf, seen)...)
					continue
				case leaf.forwarding() && !r.outsideCall(n, v.call):
					continue
				case leaf.forwarding():
					leaf = value{kind: program.ReadUnread, name: "parameter of a function a func value is given", in: callee, cut: leaf.cut}
				}
				leaves = append(leaves, r.endLeaf(leaf))
			}
		}
		return leaves
	}
	return []value{r.endLeaf(r.leaf(n, v))}
}

// mapHeld is mapAt at v's call, a call of n's body or of a function literal n holds. Package api's
// arguments are read off the syntax in n's own sink, where a parameter of the literal reads as
// unread. Another package's summary reads them in the literal's frame, so a value a parameter of
// the literal brings is unread there: the census does not see what calls the literal.
func (r *reader) mapHeld(n *node, v value, leaf value, seen map[followKey]bool) []value {
	if v.callIn == nil || n.api {
		return r.mapAt(n, v.call, leaf, seen)
	}
	var leaves []value
	for _, got := range r.mapAt(v.callIn, v.call, leaf, seen) {
		if got.forwarding() {
			got = value{kind: program.ReadUnread, name: "parameter of a function literal", in: v.callIn, cut: got.cut}
		}
		leaves = append(leaves, got)
	}
	return leaves
}

// leaf is v as a leaf of n.
func (r *reader) leaf(n *node, v value) value {
	if v.in == nil {
		v.in = n
	}
	return v
}

// endLeaf is a read's not-found whose pgx.ErrNoRows the path tests and leaves, read as the
// database's own error.
func (r *reader) endLeaf(v value) value {
	if v.kind == program.ReadNotFound && v.ended {
		v.kind = program.ReadDatabase
	}
	return v
}

// mapAt is each origin leaf, a value a parameter of the function c runs brings, comes from at c,
// a call of n's, followed in n: the argument of a parameter; the returns of each function c passes
// a func parameter that is called, or n's own func parameter it passes on; each argument c lists
// for a variadic parameter, or n's own variadic parameter it spreads on, or the elements of a
// slice literal it spreads.
func (r *reader) mapAt(n *node, c *call, leaf value, seen map[followKey]bool) []value {
	carry := func(values []value) []value {
		var leaves []value
		for _, each := range values {
			each.ended, each.cut = each.ended || leaf.ended, unionRoutes(each.cut, leaf.cut)
			leaves = append(leaves, r.follow(n, each, seen)...)
		}
		return leaves
	}
	unread := []value{r.leaf(n, value{kind: program.ReadUnread, name: "argument the census reads nothing of", cut: leaf.cut})}
	switch leaf.kind {
	case program.ReadParam:
		return carry(r.argument(n, c, leaf.number))
	case program.ReadParamCall:
		return r.passedReturns(n, c, leaf.number, leaf, seen)
	case program.ReadRowParam:
		return r.rowAt(n, c, leaf, seen)
	case program.ReadVariadic:
		if !n.api && c.site != nil {
			var leaves []value
			for index := leaf.number; index < c.site.Call.Arity; index++ {
				leaves = append(leaves, carry(r.argument(n, c, index))...)
			}
			return leaves
		}
		if !n.api || c.expr == nil || leaf.number > len(c.expr.Args) {
			return unread
		}
		if !c.expr.Ellipsis.IsValid() {
			var leaves []value
			for index := leaf.number; index < len(c.expr.Args); index++ {
				leaves = append(leaves, carry(r.argument(n, c, index))...)
			}
			return leaves
		}
		spread := c.expr.Args[len(c.expr.Args)-1]
		if param := r.sinkOf(n).VariadicParam(spread); param >= 0 {
			return []value{r.leaf(n, value{kind: program.ReadVariadic, number: param, ended: leaf.ended, cut: leaf.cut})}
		}
		elements, ok := r.sinkOf(n).SpreadElements(spread)
		if !ok {
			return unread
		}
		var leaves []value
		for _, element := range elements {
			var values []value
			for _, origin := range r.sinkOf(n).Origins(element) {
				values = append(values, r.origin(n, origin))
			}
			leaves = append(leaves, carry(values)...)
		}
		return leaves
	}
	return []value{leaf}
}

// passedReturns is each origin of result leaf.result of the function argument index of c, a call
// of n's, passes (index -1 its receiver), followed: the returns of each function the argument can
// be (funcsOf), and a func parameter of n's it passes on, as a ReadParamCall of n's run where leaf
// is. A parameter the passed function brings is read at the call that runs it, where leaf began
// (value.runs), and is unread where no such call is known, as for a callback code outside the
// module runs.
func (r *reader) passedReturns(n *node, c *call, index int, leaf value, seen map[followKey]bool) []value {
	all := r.argumentFuncs(n, c, index)
	var leaves []value
	if all.unread {
		leaves = append(leaves, r.leaf(n, value{kind: program.ReadUnread, name: "argument the census reads nothing of", cut: leaf.cut}))
	}
	for _, param := range all.params {
		leaves = append(leaves, r.leaf(n, value{kind: program.ReadParamCall, number: param, result: leaf.result, ended: leaf.ended, cut: leaf.cut,
			runner: leaf.runner, runs: leaf.runs}))
	}
	if leaf.kind == program.ReadParamCall && leaf.runs != nil {
		return append(leaves, r.calledReturns(leaf.runner, leaf.runs, all.fns, leaf, seen)...)
	}
	return append(leaves, r.calledReturns(n, nil, all.fns, leaf, seen)...)
}

// calledReturns is each origin of result leaf.result of each of fns, functions a func value can
// be, followed (returnLeaves). A parameter a function brings is read at at, the call of n's
// through the value, and is unread where there is none, since code the census does not read calls
// the function a func value is given.
func (r *reader) calledReturns(n *node, at *call, fns []*node, leaf value, seen map[followKey]bool) []value {
	var leaves []value
	for _, each := range fns {
		if r.walkStopped[each.name] {
			continue
		}
		cut := unionRoutes(leaf.cut, r.routeStopped[each.name])
		for _, got := range r.returnLeaves(each, leaf.result) {
			got.ended, got.cut = got.ended || leaf.ended, unionRoutes(got.cut, cut)
			got.calledBack = got.calledBack || leaf.kind == program.ReadCallback && leaf.call.collects()
			switch {
			case got.forwarding() && at != nil:
				leaves = append(leaves, r.mapAt(n, at, got, seen)...)
				continue
			case got.forwarding():
				got = value{kind: program.ReadUnread, name: "parameter of a function a func value is given", in: each, cut: got.cut}
			}
			leaves = append(leaves, r.endLeaf(got))
		}
	}
	return leaves
}

// returnLeaves is each origin of fn's result, followed from fn's own returns, each once, read once
// for every call of fn and every call through a func value that can be fn. Where the returns lead
// back to a function whose returns are still being read, that read gives what it gave last
// (returnsGuess, none at first), and the first function of the cycle reads its returns again
// until no read in it gives other leaves; a read that leads back further out is kept by none, so
// it is read again from the start where it is next met. The leaves are the least set the cycle's
// returns give, whatever function of it the follow meets first.
func (r *reader) returnLeaves(fn *node, result int) []value {
	key := followKey{fn: fn, result: result}
	if leaves, ok := r.returnsRead[key]; ok {
		return leaves
	}
	if depth, reading := r.returnsReading[key]; reading {
		r.returnsLow = min(r.returnsLow, depth)
		return r.returnsGuess[key]
	}
	depth := len(r.returnsReading)
	r.returnsReading[key] = depth
	defer delete(r.returnsReading, key)
	outerLow, outerGrew := r.returnsLow, r.returnsGrew
	for {
		r.returnsLow, r.returnsGrew = math.MaxInt, false
		seen := map[followKey]bool{}
		var leaves []value
		for _, from := range r.returnsOf(fn, result) {
			leaves = append(leaves, r.follow(fn, from, seen)...)
		}
		leaves = uniqueValues(leaves)
		grew := !sameValues(leaves, r.returnsGuess[key])
		low, innerGrew := r.returnsLow, r.returnsGrew
		switch {
		case low == depth && (grew || innerGrew):
			r.returnsGuess[key] = leaves
			continue
		case low >= depth:
			delete(r.returnsGuess, key)
			r.returnsRead[key] = leaves
			r.returnsLow, r.returnsGrew = outerLow, outerGrew
		default:
			r.returnsGuess[key] = leaves
			r.returnsLow, r.returnsGrew = min(outerLow, low), outerGrew || innerGrew || grew
		}
		return leaves
	}
}

// valueKey is a value as a comparable key, its alternatives and its cut routes as text.
type valueKey struct {
	kind                     program.ReadKind
	number, result, variadic int
	name, of, cut            string
	call, runs               *call
	at                       token.Pos
	ended, calledBack        bool
	in, sameRead, runner     *node
	target, frame            *node
}

func (v value) valueKey() valueKey {
	key := valueKey{
		kind: v.kind, number: v.number, result: v.result, variadic: v.variadic, name: v.name, cut: strings.Join(v.cut, "\x00"), call: v.call,
		at: v.at, ended: v.ended, calledBack: v.calledBack, in: v.in, sameRead: v.sameRead, target: v.target, frame: v.frame,
		runner: v.runner, runs: v.runs,
	}
	if len(v.of) > 0 {
		var of strings.Builder
		for _, each := range v.of {
			fmt.Fprintf(&of, "%v\x01", each.valueKey())
		}
		key.of = of.String()
	}
	return key
}

// uniqueValues is values with each value once, in the order each first comes.
func uniqueValues(values []value) []value {
	held := make(map[valueKey]bool, len(values))
	var unique []value
	for _, each := range values {
		if key := each.valueKey(); !held[key] {
			held[key] = true
			unique = append(unique, each)
		}
	}
	return unique
}

// sameValues reports whether values and other, each with each value once, hold the same values.
func sameValues(values, other []value) bool {
	if len(values) != len(other) {
		return false
	}
	held := make(map[valueKey]bool, len(other))
	for _, each := range other {
		held[each.valueKey()] = true
	}
	return !slices.ContainsFunc(values, func(each value) bool { return !held[each.valueKey()] })
}

// rowAt is leaf, the Scan of a pgx.Row parameter, at c, a call of n's that passes the row: a read
// of one row, still at the Scan, where a QueryRow on a DatabaseReceivers type or a
// pgx.BatchResults answers the row c passes, which a one-row stop of n, the function that runs
// the QueryRow, holds by its statement's hash; the Scan of n's own pgx.Row parameter where c
// passes that on; the returns of the Scan of a type of the module, walked as a function of the
// module, where c passes a value of that type; unread for any other row. It is read from n's
// syntax in package api and from the call's rows (Call.Rows) in any other package, where a value
// of a type of the module is unread. A Scan whose destinations take its function's variadic
// parameter is unread where c gives that parameter an argument that is not inert (inertVariadic).
// Where c spreads n's own variadic parameter on, the Scan of n's own row parameter is held to it
// at each call of n the follow maps it to, and any other row to it at every call of n
// (callersInert).
func (r *reader) rowAt(n *node, c *call, leaf value, seen map[followKey]bool) []value {
	read, always, param, hash := false, false, -1, ""
	switch {
	case c == nil:
	case n.api:
		if c.expr != nil && leaf.number < len(c.expr.Args) {
			argument := c.expr.Args[leaf.number]
			read, always, param, hash = r.sinkOf(n).RowOrigin(argument)
			if scan := r.moduleScan(argument); !read && param < 0 && scan != nil {
				var leaves []value
				for _, from := range r.returnsOf(scan, 0) {
					for _, got := range r.follow(scan, from, seen) {
						got.ended, got.cut = got.ended || leaf.ended, unionRoutes(got.cut, leaf.cut)
						if got.forwarding() {
							got = value{kind: program.ReadUnread, name: "parameter of the Scan of a row of the module", in: scan, cut: got.cut}
						}
						leaves = append(leaves, r.endLeaf(got))
					}
				}
				return leaves
			}
		}
	case c.site != nil:
		if at := slices.IndexFunc(c.site.Call.Rows, func(held program.Held) bool { return held.Arg == leaf.number }); at >= 0 {
			param = c.site.Call.Rows[at].Param
			read, always = param < 0, param == -2
			if param == -1 {
				hash = n.fn.Package.Strings[c.site.Call.Rows[at].Statement]
			}
		}
	}
	if leaf.variadic > 0 {
		inert, forwards := r.inertVariadic(n, c)
		if !inert || forwards > 0 && param < 0 && !r.callersInert(n, map[*node]bool{}) {
			return []value{r.leaf(n, value{kind: program.ReadUnread, name: "row scanned into destinations its call does not give inert", cut: leaf.cut})}
		}
		leaf.variadic = 0
		if param >= 0 {
			leaf.variadic = forwards
		}
	}
	switch {
	case always:
		leaf.kind, leaf.number = program.ReadDatabase, 0
		return []value{leaf}
	case read:
		leaf.kind, leaf.number, leaf.name = program.ReadNotFound, 0, hash
		return []value{r.endLeaf(r.pinned(n, leaf))}
	case param >= 0:
		leaf.number = param
		return []value{leaf}
	}
	return []value{r.leaf(n, value{kind: program.ReadUnread, name: "row the census cannot follow", cut: leaf.cut})}
}

// inertVariadic reports whether c, a call of n's, gives its callee's variadic parameter only inert
// arguments (program.Sink.InertVariadic): read from n's syntax in package api, and from the
// call's summary (Call.InertVariadic) in any other package. forwards is the index+1 of n's own
// variadic parameter where c spreads it on, whose arguments each call of n gives; 0 for none.
func (r *reader) inertVariadic(n *node, c *call) (inert bool, forwards int) {
	switch {
	case c == nil:
	case n.api:
		if c.expr != nil {
			return r.sinkOf(n).InertVariadic(c.expr)
		}
	case c.site != nil:
		return c.site.Call.InertVariadic, c.site.Call.ForwardsVariadic
	}
	return false, 0
}

// callersInert reports whether every call of n gives n's variadic parameter only inert arguments
// (inertVariadic), each that spreads its own function's on held to it at every call of that
// function, and n is no function a call runs through a value, whose arguments the census does not
// see.
func (r *reader) callersInert(n *node, seen map[*node]bool) bool {
	if seen[n] {
		return true
	}
	seen[n] = true
	if r.takenAsValue(n) {
		return false
	}
	for _, caller := range r.all {
		for _, each := range caller.calls {
			if !slices.Contains(r.followed(each), n) {
				continue
			}
			if inert, forwards := r.inertVariadic(caller, each); !inert || forwards > 0 && !r.callersInert(caller, seen) {
				return false
			}
		}
	}
	return true
}

// moduleScan is the Scan method of the type of expression where that is a type of the module,
// as the census holds it; nil for any other expression.
func (r *reader) moduleScan(expression ast.Expr) *node {
	t := r.pass.TypesInfo.TypeOf(expression)
	if t == nil {
		return nil
	}
	object, _, _ := types.LookupFieldOrMethod(t, true, nil, "Scan")
	fn, ok := object.(*types.Func)
	if !ok || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) {
		return nil
	}
	return r.nodeOf(fn)
}

func unionRoutes(routes, more []string) []string {
	for _, each := range more {
		if !slices.Contains(routes, each) {
			routes = append(slices.Clone(routes), each)
		}
	}
	return routes
}

// passedFunction is the function expression, a func value n passes to a call, names, as
// program.Sink.FuncValue reads it; nil for any other func value.
func (r *reader) passedFunction(n *node, expression ast.Expr) *node {
	lit, fn := r.sinkOf(n).FuncValue(expression)
	switch {
	case lit != nil:
		return r.byLit[lit]
	case fn != nil:
		return r.nodeOf(fn)
	}
	return nil
}

// followed is each function c runs that a value read off its result is followed into: those the
// program resolves it to, or, for a call of package api the summary keeps nothing of, the function
// of package api its syntax names.
func (r *reader) followed(c *call) []*node {
	switch {
	case c == nil:
		return nil
	case len(c.callees) > 0:
		return c.callees
	case c.called != nil:
		if callee := r.byObject[c.called.Origin()]; callee != nil {
			return []*node{callee}
		}
	}
	return nil
}
