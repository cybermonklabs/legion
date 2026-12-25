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

type followKey struct {
	call   *call
	fn     *node
	result int
	field  *types.Var
}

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

func (r *reader) leaf(n *node, v value) value {
	if v.in == nil {
		v.in = n
	}
	return v
}

func (r *reader) endLeaf(v value) value {
	if v.kind == program.ReadNotFound && v.ended {
		v.kind = program.ReadDatabase
	}
	return v
}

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
