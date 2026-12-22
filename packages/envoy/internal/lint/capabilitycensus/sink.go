package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"iter"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// The sink: a refusal is read where its status is written (program.WritesStatus) and where an
// error reaches a refusal writer.
//
// A WritesStatus site writes a constant status, the status of a code (Code's Status, or the result
// of a function Census.StatusAnswerers names, given a code), the status a parameter of its
// function holds, the status a function outside the module writes as Census.StatusReaders says,
// or a status the census cannot read: any other function outside the module (but those
// Census.NoStatus names), an unnamed ServeHTTP of another module (Census.ServeHTTP), a Hijack, a
// result of any other function, and any other value. A constant of 400 or more is a refusal of that
// status with no code, a constant 3xx on any route but a GET is one too, a code's status is that
// code's refusal, and a status the census cannot read is a refusal with an unread code, which
// code.refuses counts. A status or a code a parameter holds is followed to each call of the
// function, one hop at a time, and its refusal is the caller's, at the call, as a writer's code is
// its caller's: a ResponseWriter's WriteHeader that forwards its parameter unchanged forwards it,
// and one that changes it reads it as unread.
//
// An error that reaches an error writer (handlerErrorWriters) is followed by a closed set: to
// nil; to an error built or converted to of a type a writer maps, apiError among them (errorf);
// to a package-level error a writer maps, or that a refusal makes (refusalVars), or that is
// pgx.ErrNoRows; to a pgx read of one row, whose not-found the writer answers; to the database's
// own error (program.ReadDatabase), a refusal only through a mapping a writer or the write names;
// through a local the function gives each value it holds (program.Sink), fmt.Errorf's %w operands
// and errors.Join's operands, and a range over a slice or an array literal; to a parameter,
// followed at each call of its function; into a static call of the module, or a call of a method
// of an interface of the module that no type outside the module can be the value of, each of whose
// returns is followed so; and into a call through a func value, each function the value can be
// followed so (funcsOf). Every other origin reaches the writer as a refusal with an unread code,
// the function's that hands it the error (or that a parameter brings it from), at its call. A code
// that reaches a writer's code parameter takes the same rule.
//
// A pgx read's error is a 404 refusal of the code the writers map pgx.ErrNoRows to (NOT_FOUND),
// made by each function that returns it, or hands it a writer itself, at the read: a stored row's
// rule, which the judge reaches by calling the same read, or a site stop pins by function.

// value is how a status, a code or an error is read in one function (program.ReadKind), with the
// call a result is read off resolved to the census's call. A leaf follow reaches carries besides:
// ended, that pgx.ErrNoRows was tested and left on the path to it, so a read's error is the
// database's own there; cut, the routes whose route stop the path runs through, on which the leaf
// is that stop's; in, the function whose own body holds it; and calledBack, that it comes from a
// function a pgx collector calls back, which no walk enters, so a refusal the census counts where
// it is made (a mapped sentinel's or type's) counts at the sink instead (sinkMade).
type value struct {
	kind       program.ReadKind
	number     int
	result     int
	name       string
	call       *call
	at         token.Pos
	of         []value
	ended      bool
	cut        []string
	in         *node
	calledBack bool
	// sameRead is the function whose same-read stop holds this read of one row (pinned), whose
	// writers readAnswered keeps for it (reader.sameReadBy); nil for any other value.
	sameRead *node
	// variadic is, for the Scan of a pgx.Row parameter, the index+1 of the variadic parameter
	// whose arguments its destinations take (program.Origin's Variadic), which each call that
	// passes the row must give as inert ones; 0 for none.
	variadic int
	// callIn is, where call is a call of a function literal the reading function holds (a value
	// the literal assigns to the function's variable), that literal; nil for a call of the
	// function's own body.
	callIn *node
	// field is the field of package api an error is read off (program.ReadField, fields.go).
	field *types.Var
	// target is the function a func value names (program.ReadFunc), and frame the function whose
	// frame a capture's values are read in (program.ReadCapture).
	target, frame *node
	// runs is, for a ReadParamCall, the call through a func parameter that runs what the parameter
	// is given, a call of runner's: what a call passes there is run at runs, whose arguments its own
	// parameters take (passedReturns); nil for any other value.
	runner *node
	runs   *call
	// methods are, for an argument a call outside the module is given (program.ReadArgument) and
	// for an interface's method value (a program.ReadFunc with no target), the methods of the
	// production closure it can run (passedType); why is what keeps the walk from listing them,
	// "" where nothing does.
	methods []*node
	why     string
}

// forwarding reports whether a leaf is a value a parameter of its function brings: the
// parameter, a call of a func parameter, an element of the variadic parameter, or the Scan of a
// pgx.Row parameter.
func (v value) forwarding() bool {
	return v.kind == program.ReadParam || v.kind == program.ReadParamCall || v.kind == program.ReadVariadic || v.kind == program.ReadRowParam
}

// statusSite is one WritesStatus site of a function: where (NoPos for a function read from its
// summary alone), the function it calls ("" for WriteHeader), how it reads each status, and its
// key among the function's sites of its form.
type statusSite struct {
	at    token.Pos
	held  program.Pos
	name  string
	reads []value
	key   SiteKey
}

// forward is a status a function writes that a parameter of its own holds: the parameter's index,
// whether it holds a code whose status is written, and, for a code whose status is the call's,
// where that status comes from (statusFrom).
type forward struct {
	param  int
	code   bool
	status int
}

// statusFrom is a status as a forward keeps it: a constant (> 0), the parameter p (-(p+1)), or none
// (0).
func statusFrom(v value) int {
	switch v.kind {
	case program.ReadConstant:
		return v.number
	case program.ReadParam:
		return -(v.number + 1)
	}
	return 0
}

// sinkTable is what the census table says of the sinks.
type sinkTable struct {
	answerers map[string]string
	readers   map[string]StatusReader
	noStatus  map[string]string
	serveHTTP map[SiteKey]string
}

// sinkOf is the reading of n's own body, a function of package api, as program.Sink reads it.
func (r *reader) sinkOf(n *node) *program.Sink {
	if sink, ok := r.sinks[n]; ok {
		return sink
	}
	var sig *types.Signature
	switch {
	case n.object != nil:
		sig = n.object.Signature()
	case n.lit != nil:
		sig, _ = r.pass.TypesInfo.TypeOf(n.lit).(*types.Signature)
	}
	sink := program.NewSink(r.pass.TypesInfo, n.body, sig)
	sink.ReadBodies(func(fn *types.Func) *ast.BlockStmt {
		if declared := r.byObject[fn]; declared != nil {
			return declared.body
		}
		return nil
	})
	r.sinks[n] = sink
	return sink
}

// origin is o, read in n's body, as a value.
func (r *reader) origin(n *node, o program.Origin) value {
	v := value{kind: o.Kind, number: o.Value, result: o.Result, name: o.Name, at: o.At, ended: o.Ended, variadic: o.Variadic}
	if o.Call != nil {
		if v.call = n.callAt(o.Call); v.call == nil {
			v.callIn, v.call = r.heldCall(n, o.Call)
			if v.callIn != nil && !enters(n, v.callIn) {
				return value{kind: program.ReadUnread, name: detachedCall}
			}
		}
	}
	switch o.Kind {
	case program.ReadFunc:
		if target := r.passedFunction(n, o.Expr); target != nil {
			return value{kind: program.ReadFunc, target: target}
		}
		if method, ok := r.methodValue(o.Expr); ok {
			return method
		}
		return value{kind: program.ReadUnread, name: "function the census holds none of"}
	case program.ReadCapture:
		return r.captured(n, o.Var, o.Elements)
	case program.ReadStored:
		if o.Var == nil {
			return value{kind: program.ReadStored, name: o.Name}
		}
		if key := r.keyer.Key(o.Var.Origin()); key != "" {
			return value{kind: program.ReadStored, name: key}
		}
		return value{kind: program.ReadUnread, name: "stored " + o.Var.Name()}
	case program.ReadUnread:
		if o.Var != nil && o.Var.IsField() {
			return value{kind: program.ReadField, name: o.Name, field: o.Var}
		}
	}
	for _, each := range o.Of {
		v.of = append(v.of, r.origin(n, each))
	}
	if v.kind == program.ReadArgument {
		v.name, v.methods, v.why = r.passedSyntax(o.Expr, o.Elements)
	}
	if v.kind == program.ReadResult && v.name == "" && v.call == nil {
		return value{kind: program.ReadUnread, name: "call of no function the census holds"}
	}
	return r.pinned(n, v)
}

// read is read, of n's summary, as a value.
func (r *reader) read(n *node, read program.Read) value {
	switch read.Kind {
	case program.ReadFunc:
		if read.Interface > 0 {
			held := n.fn.Package.Interfaces[read.Interface-1]
			methods, why := r.implementedBy(held.Key, held.Name, 1, r.prog.Implementers(n.fn.Package, read.Interface, read.Value))
			return value{kind: program.ReadFunc, name: held.Name, methods: methods, why: why}
		}
		fn := r.prog.Function(n.fn.Package, read.Value)
		if target := r.nodes[fn]; target != nil {
			return value{kind: program.ReadFunc, target: target}
		}
		if fn == nil {
			inert := value{kind: program.ReadInert}
			if refs := n.fn.Package.Refs; read.Value < 0 && -read.Value <= len(refs) {
				inert.name = refs[-read.Value-1].Path + "." + refs[-read.Value-1].Name
			}
			return inert
		}
		return value{kind: program.ReadUnread, name: "function the census holds none of"}
	case program.ReadCapture:
		frame := r.nodes[r.prog.Function(n.fn.Package, read.Value)]
		if frame == nil || frame.fn == nil {
			return value{kind: program.ReadUnread, name: "capture the census holds no frame of"}
		}
		v := value{kind: program.ReadCapture, frame: frame}
		for _, each := range read.Of {
			v.of = append(v.of, r.read(frame, each))
		}
		return v
	}
	v := value{kind: read.Kind, number: read.Value, result: read.Result, name: n.fn.Package.Strings[read.Name], ended: read.Ended, variadic: read.Variadic}
	holder := n
	if read.In > 0 {
		if holder = r.nodes[r.prog.Function(n.fn.Package, read.In)]; holder == nil || holder.fn == nil {
			return value{kind: program.ReadUnread, name: "call of no function the census holds"}
		}
		if !enters(n, holder) {
			return value{kind: program.ReadUnread, name: detachedCall}
		}
		v.callIn = holder
	}
	if read.Call > 0 && read.Call <= len(holder.fn.Calls) {
		site := holder.fn.Calls[read.Call-1]
		for _, c := range holder.calls {
			if c.site == site {
				v.call = c
			}
		}
	}
	for _, each := range read.Of {
		v.of = append(v.of, r.read(n, each))
	}
	if v.kind == program.ReadArgument {
		v.methods, v.why = r.passedRead(n.fn.Package, read)
	}
	if v.kind == program.ReadResult && v.name == "" && v.call == nil {
		return value{kind: program.ReadUnread, name: "call of no function the census holds"}
	}
	return r.pinned(n, v)
}

// heldCall is expression, a call one of the function literals n holds makes, with that literal;
// nil where none makes it.
func (r *reader) heldCall(n *node, expression *ast.CallExpr) (*node, *call) {
	if n.body == nil || expression.Pos() < n.body.Pos() || expression.End() > n.body.End() {
		return nil, nil
	}
	var holder *node
	var found *call
	ast.Inspect(n.body, func(visited ast.Node) bool {
		lit, ok := visited.(*ast.FuncLit)
		switch {
		case found != nil:
			return false
		case !ok:
			return true
		case expression.Pos() < lit.Pos() || expression.End() > lit.End():
			return false
		}
		if each := r.byLit[lit]; each != nil {
			if c := each.callAt(expression); c != nil {
				holder, found = each, c
			}
		}
		return true
	})
	return holder, found
}

// detachedCall names a call of a function literal the walk does not enter with the function that
// holds it (a literal of a go statement or of an asynchronous call). The census leaves its result
// unread, since the walk counts no refusal that literal makes.
const detachedCall = "call of a function literal run apart"

// enters reports whether the walk enters lit with n: a literal n holds, at any depth, through
// literals that each run where their holder does (node.literals).
func enters(n, lit *node) bool {
	for _, each := range n.literals {
		if each == lit || enters(each, lit) {
			return true
		}
	}
	return false
}

// pinned is v, read in n, with a read of one row a stop of n holds read as the database's own
// error, which makes no refusal: one whose statement a one-row stop pins (Census.OneRow), where
// a one-row stop can hold that statement; one whose statement n builds at run time and a
// built-statement stop pins by the code that builds it (Census.Built); and one whose statement,
// or the code that builds it, a same-read stop pins (Census.SameRead), which holds only on routes
// whose judge reaches an earlier read it names (sameReadFaults).
func (r *reader) pinned(n *node, v value) value {
	if v.kind != program.ReadNotFound || v.name == "" {
		return v
	}
	pin, built := r.builtHash(n, v)
	if !built {
		pin = v.name
	}
	_, builtStop := r.built[n.name][pin]
	_, oneRow := r.oneRow[n.name][pin]
	_, sameRead := r.sameRead[n.name][pin]
	switch {
	case built && builtStop:
	case !built && oneRow && slices.ContainsFunc(r.rowStatements(n), func(each program.StatementPin) bool { return each.Hash == pin && each.OneRow }):
	case sameRead:
		v.sameRead = n
	default:
		return v
	}
	v.kind = program.ReadDatabase
	return v
}

// statusSites is each WritesStatus site of n's own body: package api's read from its syntax, any
// other's from its summary.
func (r *reader) statusSites(n *node) []statusSite {
	if sites, ok := r.statuses[n]; ok {
		return sites
	}
	var sites []statusSite
	add := func(site statusSite) {
		form := site.name[strings.LastIndex(site.name, ".")+1:]
		if site.name == "" {
			form = "WriteHeader"
		}
		ordinal := 1
		for _, held := range sites {
			if held.key.Form == form {
				ordinal++
			}
		}
		site.key = SiteKey{Function: n.name, Form: form, Ordinal: ordinal}
		sites = append(sites, site)
	}
	switch {
	case n.api:
		for _, each := range r.sinkOf(n).Sites() {
			site := statusSite{at: each.At, name: each.Name}
			for _, read := range each.Reads {
				site.reads = append(site.reads, r.origin(n, read))
			}
			add(site)
		}
	case n.fn != nil:
		for _, each := range n.fn.Function.Census {
			if each.Kind != program.WritesStatus {
				continue
			}
			site := statusSite{held: each.At, name: n.fn.Package.Strings[each.Name]}
			for _, read := range each.Status {
				site.reads = append(site.reads, r.read(n, read))
			}
			add(site)
		}
	}
	r.statuses[n] = sites
	return sites
}

// atSite reports whether c is one of n's WritesStatus sites, whose status the site reads itself.
func (r *reader) atSite(n *node, c *call) bool {
	return slices.ContainsFunc(r.statusSites(n), func(site statusSite) bool {
		if c.expr != nil {
			return site.at == c.expr.Pos()
		}
		return c.site != nil && site.held == c.site.Call.At
	})
}

// returnsOf is where n's result index comes from at its returns. A result n's reading keeps no
// entry of is nil: the summary leaves out a result that is nil at every return, and keeps every
// other error or code result; any other result holds no error. A function of no reading is unread.
func (r *reader) returnsOf(n *node, index int) []value {
	switch {
	case n.api:
		for _, returned := range r.sinkOf(n).Returns() {
			if returned.Result == index {
				var from []value
				for _, origin := range returned.From {
					from = append(from, r.origin(n, origin))
				}
				return from
			}
		}
	case n.fn != nil:
		for _, returned := range n.fn.Function.Returns {
			if returned.Result == index {
				var from []value
				for _, read := range returned.From {
					from = append(from, r.read(n, read))
				}
				return from
			}
		}
	default:
		return []value{{kind: program.ReadUnread, name: "result the census reads nothing of"}}
	}
	return []value{{kind: program.ReadNil}}
}

// argument is where argument index of c, a call of n's, comes from, as the error or the code it
// is: read from n's syntax in package api, and from the call's error arguments (Call.Errors) in
// any other package, where the summary keeps only an error's. Where c's arguments are the results
// of one call (f(g())), argument index is that call's result index.
func (r *reader) argument(n *node, c *call, index int) []value {
	unread := []value{{kind: program.ReadUnread, name: "argument the census reads nothing of"}}
	if !n.api {
		if c.site == nil {
			return unread
		}
		at := slices.IndexFunc(c.site.Call.Errors, func(each program.ArgFrom) bool { return each.Index == index })
		if at < 0 {
			return unread
		}
		var values []value
		for _, read := range c.site.Call.Errors[at].From {
			values = append(values, r.read(n, read))
		}
		return values
	}
	if c.expr == nil {
		return unread
	}
	sink := r.sinkOf(n)
	var origins []program.Origin
	switch inner := sink.Spread(c.expr); {
	case inner != nil:
		origins = sink.ResultOrigins(inner, index)
	case index >= len(c.expr.Args) || c.expr.Ellipsis.IsValid() && index >= len(c.expr.Args)-1:
		return unread
	default:
		origins = sink.Origins(c.expr.Args[index])
	}
	var values []value
	for _, origin := range origins {
		values = append(values, r.origin(n, origin))
	}
	return values
}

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

// writtenStatus is what v, a status a WritesStatus site of n writes, writes: the codes it refuses
// with, and the parameters of n it forwards.
func (r *reader) writtenStatus(n *node, v value) ([]code, []forward) {
	switch v.kind {
	case program.ReadNone:
		return nil, nil
	case program.ReadConstant:
		if v.number >= http.StatusMultipleChoices && v.number < http.StatusInternalServerError {
			return []code{{status: v.number}}, nil
		}
		return nil, nil
	case program.ReadParam:
		return nil, []forward{{param: v.number}}
	case program.ReadCodeStatus:
		return r.writtenCode(n, v.of[0], 0)
	case program.ReadResult:
		if _, answers := r.sinkTable.answerers[v.name]; answers && len(v.of) == 2 {
			return r.writtenCode(n, v.of[0], statusFrom(v.of[1]))
		}
		return r.returnedStatus(n, v.call, v.number)
	case program.ReadField:
		if r.replayed[v.name] {
			return nil, nil
		}
	case program.ReadEither:
		var codes []code
		var forwards []forward
		for _, each := range v.of {
			more, passed := r.writtenStatus(n, each)
			codes, forwards = unionCodes(codes, more), unionForwards(forwards, passed)
		}
		return codes, forwards
	}
	return []code{unreadable}, nil
}

// returnedStatus is what n writes off the status c, a call of a function of package api, returns
// as its result index: each of that function's returns there, read as a status, a parameter of its
// read at the call. A call of any other function, and one met again on the same path, is a status
// the census cannot read.
func (r *reader) returnedStatus(n *node, c *call, index int) ([]code, []forward) {
	callees := r.followed(c)
	if len(callees) != 1 || !callees[0].api || r.statusFollowing[c] {
		return []code{unreadable}, nil
	}
	r.statusFollowing[c] = true
	defer delete(r.statusFollowing, c)
	callee := callees[0]
	var codes []code
	var forwards []forward
	for _, origin := range r.sinkOf(callee).StatusReturns(index) {
		more, passed := r.writtenStatus(callee, r.origin(callee, origin))
		codes = unionCodes(codes, more)
		for _, f := range passed {
			more, onward := r.passedTo(n, c, f)
			codes, forwards = unionCodes(codes, more), unionForwards(forwards, onward)
		}
	}
	return codes, forwards
}

// readReplayed reads each struct field of package api that holds a status a ResponseWriter wrapper
// replays: one its WriteHeader method stores from its own parameter, unchanged. A status read off
// it is the one the handler wrote through the wrapper, which the handler's own site counts. Every
// other store to it must give a constant below 400, which refuses nothing; a store of anything
// else, a WritesStatus site of its own (program.StatusSite), is a status the census cannot read
// (replayStores, by where it stores).
func (r *reader) readReplayed(files []*ast.File) {
	info := r.pass.TypesInfo
	stored := map[string]bool{}
	broken := map[string][]token.Pos{}
	fieldOf := func(expression ast.Expr) string {
		selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		selection, ok := info.Selections[selector]
		if !ok || selection.Kind() != types.FieldVal {
			return ""
		}
		if name := namedKey(selection.Recv()); name != "" {
			return name + "." + selector.Sel.Name
		}
		return ""
	}
	judge := func(field string, at token.Pos, value ast.Expr, writer *types.Func) {
		if field == "" {
			return
		}
		if status := r.intConstant(value); info.Types[value].Value != nil && status < http.StatusBadRequest {
			return
		}
		if writer != nil {
			if variable := r.objectVar(value); variable != nil && writer.Signature().Params().Len() == 1 &&
				writer.Signature().Params().At(0) == variable {
				stored[field] = true
				return
			}
		}
		broken[field] = append(broken[field], at)
	}
	for _, file := range files {
		for _, declared := range file.Decls {
			fn, ok := declared.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				ast.Inspect(declared, func(each ast.Node) bool { return storeVisit(info, each, fieldOf, judge, nil) })
				continue
			}
			var writer *types.Func
			if object, ok := info.Defs[fn.Name].(*types.Func); ok && object.Name() == "WriteHeader" && object.Signature().Recv() != nil &&
				program.RespondsAsWriter(object.Signature().Recv().Type()) && !assignsParam(info, fn) {
				writer = object
			}
			ast.Inspect(fn.Body, func(visited ast.Node) bool {
				if literal, ok := visited.(*ast.FuncLit); ok {
					ast.Inspect(literal.Body, func(each ast.Node) bool { return storeVisit(info, each, fieldOf, judge, nil) })
					return false
				}
				return storeVisit(info, visited, fieldOf, judge, writer)
			})
		}
	}
	r.replayed = map[string]bool{}
	r.replayStores = map[token.Pos]bool{}
	for field := range stored {
		r.replayed[field] = true
		for _, at := range broken[field] {
			r.replayStores[at] = true
		}
	}
}

// storeVisit judges each store to a field visited makes, at the field it stores: an assignment, a
// keyed element of a struct literal, and, as no value it can judge, an increment and an address
// taken.
func storeVisit(info *types.Info, visited ast.Node, fieldOf func(ast.Expr) string, judge func(string, token.Pos, ast.Expr, *types.Func), writer *types.Func) bool {
	switch x := visited.(type) {
	case *ast.AssignStmt:
		for index, target := range x.Lhs {
			switch {
			case x.Tok != token.ASSIGN && x.Tok != token.DEFINE, len(x.Lhs) != len(x.Rhs):
				judge(fieldOf(target), target.Pos(), target, nil)
			default:
				judge(fieldOf(target), target.Pos(), x.Rhs[index], writer)
			}
		}
	case *ast.CompositeLit:
		if name := namedKey(info.TypeOf(x)); name != "" {
			if _, isStruct := info.TypeOf(x).Underlying().(*types.Struct); isStruct {
				for _, element := range x.Elts {
					if pair, ok := element.(*ast.KeyValueExpr); ok {
						if field, ok := pair.Key.(*ast.Ident); ok {
							judge(name+"."+field.Name, field.Pos(), pair.Value, nil)
						}
					}
				}
			}
		}
	case *ast.IncDecStmt:
		judge(fieldOf(x.X), x.X.Pos(), x.X, nil)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			judge(fieldOf(x.X), x.X.Pos(), x.X, nil)
		}
	}
	return true
}

// assignsParam reports whether fn's body assigns a parameter of its own or takes its address.
func assignsParam(info *types.Info, fn *ast.FuncDecl) bool {
	object, ok := info.Defs[fn.Name].(*types.Func)
	if !ok {
		return true
	}
	params := object.Signature().Params()
	assigned := false
	ast.Inspect(fn.Body, func(visited ast.Node) bool {
		var targets []ast.Expr
		switch x := visited.(type) {
		case *ast.AssignStmt:
			targets = x.Lhs
		case *ast.IncDecStmt:
			targets = []ast.Expr{x.X}
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				targets = []ast.Expr{x.X}
			}
		}
		for _, target := range targets {
			if ident, ok := ast.Unparen(target).(*ast.Ident); ok {
				for index := range params.Len() {
					assigned = assigned || info.Uses[ident] == params.At(index)
				}
			}
		}
		return !assigned
	})
	return assigned
}

// writtenCode is what v, a code whose status n writes, writes, with status the status of a code
// whose status is the call's (statusFrom).
func (r *reader) writtenCode(n *node, v value, status int) ([]code, []forward) {
	if v.kind == program.ReadNone {
		return []code{unreadable}, nil
	}
	var codes []code
	var forwards []forward
	for _, leaf := range r.follow(n, v, map[followKey]bool{}) {
		switch leaf.kind {
		case program.ReadNil:
		case program.ReadParam:
			forwards = unionForwards(forwards, []forward{{param: leaf.number, code: true, status: status}})
		case program.ReadCode:
			each, ok := r.codes[leaf.name]
			if !ok {
				codes = unionCodes(codes, []code{unreadable})
				continue
			}
			if each.status == 0 && status > 0 {
				each.status = status
			}
			codes = unionCodes(codes, []code{each})
		default:
			codes = unionCodes(codes, []code{unreadable})
		}
	}
	return codes, forwards
}

func unionForwards(forwards, more []forward) []forward {
	for _, each := range more {
		if !slices.Contains(forwards, each) {
			forwards = append(forwards, each)
		}
	}
	return forwards
}

// siteWrites is what a WritesStatus site of n writes. A store to a field a wrapper replays writes
// a status it cannot read where readReplayed says so; a store to any other field writes nothing.
func (r *reader) siteWrites(n *node, site statusSite) ([]code, []forward) {
	if site.name == "" {
		return r.writtenStatus(n, site.reads[0])
	}
	if field, store := strings.CutPrefix(site.name, "store "); store {
		if r.replayed[field] && r.replayStores[site.at] {
			return []code{unreadable}, nil
		}
		return nil, nil
	}
	if _, none := r.sinkTable.noStatus[site.name]; none {
		return nil, nil
	}
	if reader, ok := r.sinkTable.readers[site.name]; ok {
		var codes []code
		var forwards []forward
		if reader.Argument >= 0 && reader.Argument < len(site.reads) {
			codes, forwards = r.writtenStatus(n, site.reads[reader.Argument])
		}
		for _, status := range reader.Statuses {
			codes = unionCodes(codes, []code{{status: status}})
		}
		return codes, forwards
	}
	if _, named := r.sinkTable.serveHTTP[site.key]; named && site.key.Form == "ServeHTTP" {
		return nil, nil
	}
	return []code{unreadable}, nil
}

// passedTo is what n writes at c, a call of a function that forwards f: the codes it refuses with
// at the call, and the parameters of its own it forwards on.
func (r *reader) passedTo(n *node, c *call, f forward) ([]code, []forward) {
	var args []ast.Expr
	if n.api && c.expr != nil && !c.expr.Ellipsis.IsValid() {
		args = c.expr.Args
	}
	return r.passedArgs(n, args, f)
}

// passedArgs is passedTo for a call, with its arguments args (none for a call the census reads no
// argument of). A code read off the value a constructor returned in n is the constructor's
// refusal, which n already makes at the constructor's call (classify).
func (r *reader) passedArgs(n *node, args []ast.Expr, f forward) ([]code, []forward) {
	if f.param >= len(args) {
		return []code{unreadable}, nil
	}
	sink := r.sinkOf(n)
	if !f.code {
		return r.writtenStatus(n, r.origin(n, sink.StatusOf(args[f.param])))
	}
	if n.api && r.classify(n, args[f.param]).skip {
		return nil, nil
	}
	status := f.status
	if f.status < 0 {
		status = 0
		if at := -f.status - 1; at < len(args) {
			status = statusFrom(r.origin(n, sink.StatusOf(args[at])))
		}
	}
	return r.writtenCode(n, r.origin(n, sink.CodeOf(args[f.param])), status)
}

// readForwards reads, for each function, the statuses and the codes its parameters hold that it
// writes: at a WritesStatus site of its own, or passed to a function that forwards them on. A
// call that is a WritesStatus site of its own reads its status there, so the functions it runs
// add nothing to it.
func (r *reader) readForwards() {
	for changed := true; changed; {
		changed = false
		for _, n := range r.all {
			held := r.forwards[n]
			for _, site := range r.statusSites(n) {
				_, forwards := r.siteWrites(n, site)
				held = unionForwards(held, forwards)
			}
			for _, c := range n.calls {
				if r.atSite(n, c) {
					continue
				}
				for _, callee := range c.callees {
					for _, f := range r.forwards[callee] {
						_, forwards := r.passedTo(n, c, f)
						held = unionForwards(held, forwards)
					}
				}
			}
			if len(held) > len(r.forwards[n]) {
				r.forwards[n], changed = held, true
			}
		}
	}
}

// readErrorForwards reads, for each function of package api, each value its parameters bring that
// it hands an error writer, or a function that hands it on (errorForwards): a writer's error
// parameter, and each parameter, call of a func parameter and element of the variadic parameter
// the follow of what one of its calls hands on reaches, with what the path to the writer carries
// (ended, cut), which the follow at each call site keeps.
func (r *reader) readErrorForwards() {
	for _, name := range r.errorWriters {
		for _, writer := range r.named[name] {
			if index := slices.IndexFunc(writer.paramTypes, isErrorType); writer.api && index >= 0 {
				r.errorForwards[writer] = []value{{kind: program.ReadParam, number: index}}
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, n := range r.all {
			if !n.api || slices.Contains(r.errorWriters, n.name) {
				continue
			}
			held := r.errorForwards[n]
			for _, c := range n.calls {
				for _, leaf := range r.handed(n, c) {
					if !leaf.forwarding() {
						continue
					}
					f := value{kind: leaf.kind, number: leaf.number, result: leaf.result, ended: leaf.ended, cut: slices.Sorted(slices.Values(leaf.cut))}
					if !slices.ContainsFunc(held, f.sameForward) {
						held = append(held, f)
					}
				}
			}
			if len(held) > len(r.errorForwards[n]) {
				r.errorForwards[n], changed = held, true
			}
		}
	}
}

// sameForward reports whether v and other are one forwarded value.
func (v value) sameForward(other value) bool {
	return v.kind == other.kind && v.number == other.number && v.result == other.result && v.ended == other.ended && slices.Equal(v.cut, other.cut)
}

// handedKey is a value a parameter of a function forwards to an error writer, at a call of n's.
type handedKey struct {
	n       *node
	c       *call
	forward valueKey
}

// handed is each leaf the follow reaches from what c, a call of n's, hands an error writer: from
// each value a parameter of a function c runs brings to one, as n gives it at c (mapAt), read once
// for each such value.
func (r *reader) handed(n *node, c *call) []value {
	var leaves []value
	for _, callee := range c.callees {
		for _, f := range r.errorForwards[callee] {
			key := handedKey{n: n, c: c, forward: f.valueKey()}
			got, read := r.handedRead[key]
			if !read {
				got = uniqueValues(r.mapAt(n, c, f, map[followKey]bool{}))
				r.handedRead[key] = got
			}
			leaves = append(leaves, got...)
		}
	}
	return leaves
}

// leavesAt is handed, read once for each call once errorForwards is read.
func (r *reader) leavesAt(n *node, c *call) []value {
	leaves, read := r.errorLeaves[c]
	if !read {
		leaves = r.handed(n, c)
		r.errorLeaves[c] = leaves
	}
	return leaves
}

// errorCodes is the codes of the refusal leaf, an origin the follow reaches from an error that
// reaches a writer, makes at the call that hands it on: none where it carries no refusal of its
// own there (carriesNone), an unread code for every other origin.
func (r *reader) errorCodes(leaf value) []code {
	if r.carriesNone(leaf.kind, leaf.name, leaf.number, map[string]bool{}) {
		return nil
	}
	return []code{unreadable}
}

// carriesNone reports whether an origin, by its kind, name and value (and its alternatives, of),
// makes no refusal at the call that hands it on: nil, a value a parameter brings (its caller's),
// the database's own error, a read of one row (whose not-found its own function makes where a
// writer maps pgx.ErrNoRows, readAnswered, and which is the database's own error where none
// does), a built error of a type a writer maps, of a module type that has no Unwrap, Is or As
// method (an error no mapping matches, which the writer answers 500), or of one whose Unwrap and
// Is the summary read into what it carries (program's Value 1, followed in follow), a sentinel a
// writer maps or that makes a refusal, or one no writer maps whose declared value carries none,
// while no function assigns it, and an error of a call outside the module of a form that carries
// no mapped error (outsideForm).
func (r *reader) carriesNone(kind program.ReadKind, name string, number int, seen map[string]bool) bool {
	switch kind {
	case program.ReadNil, program.ReadParam, program.ReadParamCall, program.ReadVariadic, program.ReadDatabase, program.ReadNotFound:
		return true
	case program.ReadBuilt:
		if _, mapped := r.mappedTypes[name]; mapped || name == apiErrorName || number == 1 {
			return true
		}
		named := r.moduleTypes[name]
		return named != nil && !r.decidesMatch(named)
	case program.ReadVar:
		if len(r.assigners[name]) > 0 {
			return false
		}
		_, mapped := r.mappedVars[name]
		_, refusal := r.refusalVars[name]
		if mapped || refusal || r.noRows[name] {
			return true
		}
		held, ok := r.sentinels[name]
		if !ok || seen[name] || len(held.from) == 0 {
			return false
		}
		seen[name] = true
		for _, read := range held.from {
			if !r.declaredCarriesNone(held.pkg, read, seen) {
				return false
			}
		}
		return true
	case program.ReadOutside:
		return number == 1 && r.outsideForm(name)
	}
	return false
}

// declaredCarriesNone is carriesNone for a read of a sentinel's declared value, and of what a
// built error of it carries where the summary read its type's Unwrap and Is (program's Value 1).
func (r *reader) declaredCarriesNone(pkg *program.Package, read program.Read, seen map[string]bool) bool {
	if read.Kind == program.ReadEither || read.Kind == program.ReadBuilt && read.Value == 1 {
		for _, each := range read.Of {
			if !r.declaredCarriesNone(pkg, each, seen) {
				return false
			}
		}
		if read.Kind == program.ReadEither {
			return true
		}
	}
	return r.carriesNone(read.Kind, pkg.Strings[read.Name], read.Value, seen)
}

// decidesMatch reports whether named or its pointer has an Unwrap, Is or As method, which can make
// errors.Is or errors.As match an error the writer maps.
func (r *reader) decidesMatch(named *types.Named) bool {
	if matches, read := r.matches[named]; read {
		return matches
	}
	matches := false
	for _, each := range []types.Type{named, types.NewPointer(named)} {
		set := types.NewMethodSet(each)
		for _, method := range []string{"Unwrap", "Is", "As"} {
			if set.Lookup(named.Obj().Pkg(), method) != nil {
				matches = true
			}
		}
	}
	r.matches[named] = matches
	return matches
}

// outsideForm reports whether name, a function outside the module (program.ReadOutside), is a
// form whose error carries no error a writer maps where the call meets its condition: fmt.Errorf
// and errors.New, context.Context's Err while no module type declares an Err of its own, and the
// functions of argumentErrors; none of a package a writer maps an error of, or whose package-level
// variables the module changes (excluded).
func (r *reader) outsideForm(name string) bool {
	if r.excluded[packageOf(name)] {
		return false
	}
	switch name {
	case "fmt.Errorf", "errors.New":
		return true
	case "context.Context.Err":
		return !r.moduleContext
	}
	return slices.Contains(argumentErrors, name)
}

// argumentErrors are the functions outside the module, and the methods of package-level
// variables of inert types outside it, whose error is built from their arguments alone and which
// use no package-level variable the module could change but through a package-level variable the
// census checks (readOutside): each carries no error a writer maps where every argument is inert
// (program.Inert). http.Get is none, since it runs http.DefaultClient's transport.
var argumentErrors = []string{
	"encoding/json.Marshal", "encoding/json.MarshalIndent", "encoding/json.Unmarshal",
	"encoding/json/v2.Marshal", "encoding/json/v2.Unmarshal",
	"strconv.Atoi", "strconv.ParseBool", "strconv.ParseFloat", "strconv.ParseInt", "strconv.ParseUint", "strconv.Unquote",
	"time.Parse", "time.ParseDuration", "time.ParseInLocation",
	"net/url.Parse", "net/url.ParseQuery", "net/url.ParseRequestURI", "net/url.PathUnescape", "net/url.QueryUnescape",
	"encoding/hex.Decode", "encoding/hex.DecodeString",
	"encoding/base64.StdEncoding.DecodeString", "encoding/base64.URLEncoding.DecodeString",
	"encoding/base64.RawStdEncoding.DecodeString", "encoding/base64.RawURLEncoding.DecodeString",
	"github.com/google/uuid.Parse",
	"net/netip.ParseAddr", "net/netip.ParseAddrPort", "net/netip.ParsePrefix",
}

// sentinel is where a package-level error variable's declared value comes from, read off its
// package's summary.
type sentinel struct {
	pkg  *program.Package
	from []program.Read
}

// readOutside reads what the forms that carry no mapped error rest on: the functions that change
// each package-level variable (Function.Assigns), the declared value of each sentinel, the
// packages outside the module the forms do not read (one a writer maps an error of, and one whose
// variables the module changes), the module's named types, and whether a type of a package of the
// program's non-test files implements context.Context with an Err of its own (Package.Contexts);
// the served pass reads the packages the server links besides (servedPass).
func (r *reader) readOutside() {
	r.excluded, r.assigners, r.sentinels, r.moduleTypes = map[string]bool{}, map[string][]*node{}, map[string]sentinel{}, map[string]*types.Named{}
	for _, pkg := range r.prog.Packages {
		for _, each := range pkg.Sentinels {
			r.sentinels[pkg.Strings[each.Var]] = sentinel{pkg: pkg, from: each.From}
		}
		r.moduleContext = r.moduleContext || len(pkg.Contexts) > 0
	}
	for _, n := range r.all {
		if n.fn == nil {
			continue
		}
		for _, variable := range n.fn.Function.Assigns {
			name := n.fn.Package.Strings[variable]
			if !slices.Contains(r.assigners[name], n) {
				r.assigners[name] = append(r.assigners[name], n)
			}
		}
	}
	for _, names := range []iter.Seq[string]{maps.Keys(r.mappedTypes), maps.Keys(r.mappedVars), maps.Keys(r.noRows), maps.Keys(r.assigners)} {
		for name := range names {
			if path := packageOf(name); !report.InModule(path) {
				r.excluded[path] = true
			}
		}
	}
	seen := map[*types.Package]bool{}
	var visit func(pkg *types.Package)
	visit = func(pkg *types.Package) {
		if seen[pkg] {
			return
		}
		seen[pkg] = true
		if report.InModule(pkg.Path()) {
			for _, name := range pkg.Scope().Names() {
				if object, ok := pkg.Scope().Lookup(name).(*types.TypeName); ok {
					if named, ok := object.Type().(*types.Named); ok {
						r.moduleTypes[objectKey(object)] = named
					}
				}
			}
		}
		for _, imported := range pkg.Imports() {
			visit(imported)
		}
	}
	visit(r.pass.Pkg)
}

// packageOf is the package path of name, "<path>.<name>…".
func packageOf(name string) string {
	slash := strings.LastIndex(name, "/") + 1
	if dot := strings.Index(name[slash:], "."); dot >= 0 {
		return name[:slash+dot]
	}
	return name
}

// sinkFaults are the faults of what the forms that carry no mapped error rest on: each function
// that changes a package-level variable of a package outside the module, each that assigns a
// sentinel a writer maps after its declaration, and each error writer that maps an error by other
// means than errors.Is, errors.As, == or a helper of the module, or whose fallback answers a
// refusal to an error none of its branches maps.
func (c *checker) sinkFaults() []finding {
	var faults []finding
	for _, name := range slices.Sorted(maps.Keys(c.assigners)) {
		_, mapped := c.mappedVars[name]
		_, refusal := c.refusalVars[name]
		short := strings.TrimPrefix(name, report.ModulePath+"/")
		for _, n := range c.assigners[name] {
			switch {
			case !report.InModule(packageOf(name)):
				faults = append(faults, c.findingAt(n, checkRule, "it changes "+short+", a package-level variable of a package outside the module: "+
					"the census reads that package's calls as carrying no error a writer maps only while the module keeps none of its state there"))
			case mapped || refusal || c.noRows[name]:
				faults = append(faults, c.findingAt(n, checkRule, "it assigns "+short+", a sentinel a writer maps, after its declaration: "+
					"the census follows the sentinel as the error it was declared with only while no function assigns it"))
			}
		}
	}
	for _, name := range c.errorWriters {
		for _, writer := range c.named[name] {
			index := slices.IndexFunc(writer.paramTypes, isErrorType)
			if !writer.api || writer.body == nil || index < 0 || index >= len(writer.params) {
				continue
			}
			param := writer.params[index]
			if how := c.otherMeans(writer, param); how != "" {
				faults = append(faults, c.findingAt(writer, checkRule, "it maps an error by other means than errors.Is, errors.As, == and a helper of the module ("+how+
					"): the census reads an error as carrying no mapped one only where each of its writers maps by those"))
			}
			var answer *types.Var
			for at, kind := range writer.paramTypes {
				if kind != nil && at < len(writer.params) && namedKey(kind) == "net/http.ResponseWriter" {
					answer = writer.params[at]
				}
			}
			var codes []code
			for _, each := range c.fallback(writer.body.List, c.decided(writer.body, param)) {
				if c.computes(each, answer) {
					continue
				}
				for _, written := range c.branchCodes(writer, each, 0, map[*node]bool{}) {
					if written.refuses() {
						codes = unionCodes(codes, []code{written})
					}
				}
			}
			if len(codes) > 0 {
				var texts []string
				for _, each := range sortedCodes(codes) {
					texts = append(texts, each.String())
				}
				faults = append(faults, c.findingAt(writer, checkRule, "its fallback answers "+strings.Join(texts, ", ")+" to an error none of its branches maps: "+
					"the census reads an error of the forms that carry no mapped error as no refusal only at a writer whose fallback answers none"))
			}
		}
	}
	return faults
}

// otherMeans is how writer decides on its error param other than by errors.Is or errors.As, an ==
// or != against nil or a package-level variable, or a call of a function of the module, in a
// condition of an if or a switch, or a type switch over a type it cannot name; "" where it does
// not.
func (r *reader) otherMeans(writer *node, param *types.Var) string {
	info := r.pass.TypesInfo
	how := ""
	judge := func(condition ast.Node) {
		var stack []ast.Node
		ast.Inspect(condition, func(visited ast.Node) bool {
			if visited == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if ident, ok := visited.(*ast.Ident); ok && info.Uses[ident] == param && how == "" && len(stack) > 0 {
				parent := stack[len(stack)-1]
				for index := len(stack) - 1; index > 0; index-- {
					if _, paren := stack[index].(*ast.ParenExpr); !paren {
						break
					}
					parent = stack[index-1]
				}
				if !r.decidesBy(parent, ident) {
					how = types.ExprString(parent.(ast.Expr))
				}
			}
			stack = append(stack, visited)
			return true
		})
	}
	ast.Inspect(writer.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.IfStmt:
			judge(x.Cond)
		case *ast.SwitchStmt:
			if x.Tag != nil {
				judge(x.Tag)
			}
			for _, clause := range x.Body.List {
				for _, each := range clause.(*ast.CaseClause).List {
					judge(each)
				}
			}
		case *ast.TypeSwitchStmt:
			for _, clause := range x.Body.List {
				for _, each := range clause.(*ast.CaseClause).List {
					t := info.TypeOf(each)
					if pointer, ok := t.(*types.Pointer); ok {
						t = pointer.Elem()
					}
					if _, named := t.(*types.Named); how == "" && (!named || types.IsInterface(t)) && !info.Types[each].IsNil() {
						how = "a type switch case " + types.ExprString(each)
					}
				}
			}
		}
		return true
	})
	return how
}

// decidesBy reports whether parent, the expression that holds ident, the writer's error, decides
// by a mapping the census reads: an argument of errors.Is or errors.As, or of a function of the
// module, or an operand of == or != against nil or a package-level variable.
func (r *reader) decidesBy(parent ast.Node, ident *ast.Ident) bool {
	switch x := parent.(type) {
	case *ast.CallExpr:
		if slices.Contains(x.Args, ast.Expr(ident)) || slices.ContainsFunc(x.Args, func(argument ast.Expr) bool { return ast.Unparen(argument) == ident }) {
			fn := r.calledFunc(x)
			return fn != nil && fn.Pkg() != nil && ((fn.Pkg().Path() == "errors" && (fn.Name() == "Is" || fn.Name() == "As")) || report.InModule(fn.Pkg().Path()))
		}
	case *ast.BinaryExpr:
		if x.Op != token.EQL && x.Op != token.NEQ {
			return false
		}
		other := x.Y
		if ast.Unparen(x.Y) == ident {
			other = x.X
		}
		if r.pass.TypesInfo.Types[other].IsNil() {
			return true
		}
		variable := r.objectVar(other)
		return variable != nil && packageLevel(variable)
	}
	return false
}

// decided is param, a writer's error, and each local the writer's body assigns from a call that
// decides on one of those by a mapping the census reads (decidesBy), such as documentCode and
// documentError of `documentCode, documentError := documentErrorCode(err)`: a test of one of
// them is a test of the error.
func (r *reader) decided(body *ast.BlockStmt, param *types.Var) map[*types.Var]bool {
	info := r.pass.TypesInfo
	decided := map[*types.Var]bool{param: true}
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			if len(x.Rhs) != 1 {
				return true
			}
			c, ok := ast.Unparen(x.Rhs[0]).(*ast.CallExpr)
			if !ok || !slices.ContainsFunc(c.Args, func(argument ast.Expr) bool {
				ident, ok := ast.Unparen(argument).(*ast.Ident)
				variable, _ := info.Uses[ident].(*types.Var)
				return ok && decided[variable] && r.decidesBy(c, ident)
			}) {
				return true
			}
			for _, target := range x.Lhs {
				if ident, ok := target.(*ast.Ident); ok {
					if variable, ok := info.ObjectOf(ident).(*types.Var); ok {
						decided[variable] = true
					}
				}
			}
		}
		return true
	})
	return decided
}

// computes reports whether statement, one of a writer's fallback, is an assignment or a
// declaration that does not name answer, the writer's http.ResponseWriter: it writes no status,
// and a code it computes is answered only by a later statement that hands it to a writer.
func (r *reader) computes(statement ast.Node, answer *types.Var) bool {
	switch statement.(type) {
	case *ast.AssignStmt, *ast.DeclStmt:
	default:
		return false
	}
	named := false
	ast.Inspect(statement, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && answer != nil && r.pass.TypesInfo.Uses[ident] == answer {
			named = true
		}
		return !named
	})
	return !named
}

// fallback is each statement of a writer's statements that runs for an error none of its branches
// maps: each but an if or a switch that tests one of decided (in its init or its condition), of
// which its else and its default clause, up to a return.
func (r *reader) fallback(statements []ast.Stmt, decided map[*types.Var]bool) []ast.Node {
	info := r.pass.TypesInfo
	tests := func(condition ast.Node) bool {
		found := false
		ast.Inspect(condition, func(visited ast.Node) bool {
			if ident, ok := visited.(*ast.Ident); ok {
				if variable, ok := info.Uses[ident].(*types.Var); ok && decided[variable] {
					found = true
				}
			}
			return !found
		})
		return found
	}
	var nodes []ast.Node
	for _, statement := range statements {
		switch x := statement.(type) {
		case *ast.IfStmt:
			if !tests(x.Cond) && (x.Init == nil || !tests(x.Init)) {
				nodes = append(nodes, x)
				continue
			}
			switch otherwise := x.Else.(type) {
			case *ast.BlockStmt:
				nodes = append(nodes, r.fallback(otherwise.List, decided)...)
			case *ast.IfStmt:
				nodes = append(nodes, r.fallback([]ast.Stmt{otherwise}, decided)...)
			}
		case *ast.SwitchStmt, *ast.TypeSwitchStmt:
			var body *ast.BlockStmt
			if each, ok := x.(*ast.SwitchStmt); ok {
				body = each.Body
			} else {
				body = x.(*ast.TypeSwitchStmt).Body
			}
			for _, clause := range body.List {
				if each := clause.(*ast.CaseClause); each.List == nil {
					nodes = append(nodes, r.fallback(each.Body, decided)...)
				}
			}
		case *ast.ReturnStmt:
			return append(nodes, x)
		default:
			nodes = append(nodes, statement)
		}
	}
	return nodes
}

// unreadText is leaf, an origin errorCodes reads as an unread code, as a Holds stop's holdings
// name it.
func unreadText(leaf value) string {
	switch leaf.kind {
	case program.ReadBuilt:
		return "built " + leaf.name
	case program.ReadVar:
		return "var " + leaf.name
	case program.ReadOutside:
		return "call " + leaf.name + " error"
	}
	if leaf.name == "" {
		return "value"
	}
	return leaf.name
}

// answeredRead is a pgx read of one row whose error the follow reaches from an error writer: where
// it is read (NoPos for a function read from its summary alone), the function of package api that
// hands the writer the error, and the routes on which a route stop holds it on every path from
// that function.
type answeredRead struct {
	at  token.Pos
	by  *node
	cut []string
}

// readAnswered reads each pgx read of one row whose error the follow reaches from an error writer
// a function of package api hands it, with pgx.ErrNoRows not tested and left on the way: its
// function makes the not-found there, the code the writers map pgx.ErrNoRows to, on each route
// whose walk runs the function that hands the writer the error.
func (r *reader) readAnswered() {
	if len(r.notFound) == 0 {
		return
	}
	for _, n := range r.all {
		if !n.api {
			continue
		}
		for _, c := range n.calls {
			for _, leaf := range r.leavesAt(n, c) {
				if leaf.sameRead != nil {
					r.sameReadBy[leaf.sameRead] = append(r.sameReadBy[leaf.sameRead], answeredRead{at: leaf.at, by: n, cut: leaf.cut})
				}
				if leaf.kind != program.ReadNotFound {
					continue
				}
				reads := r.answered[leaf.in]
				if index := slices.IndexFunc(reads, func(read answeredRead) bool { return read.at == leaf.at && read.by == n }); index >= 0 {
					reads[index].cut = slices.DeleteFunc(slices.Clone(reads[index].cut), func(route string) bool { return !slices.Contains(leaf.cut, route) })
					continue
				}
				r.answered[leaf.in] = append(reads, answeredRead{at: leaf.at, by: n, cut: leaf.cut})
			}
		}
	}
}

// readNoRows reads each package-level error of package api whose initializer is pgx.ErrNoRows, or
// another such error, wrapped or not: a writer answers it as it answers pgx.ErrNoRows.
func (r *reader) readNoRows(files []*ast.File) {
	r.noRows = map[string]bool{notFoundName: true}
	sink := program.NewSink(r.pass.TypesInfo, &ast.BlockStmt{}, nil)
	for changed := true; changed; {
		changed = false
		for _, file := range files {
			for _, declared := range file.Decls {
				general, ok := declared.(*ast.GenDecl)
				if !ok || general.Tok != token.VAR {
					continue
				}
				for _, spec := range general.Specs {
					valueSpec, ok := spec.(*ast.ValueSpec)
					if !ok || len(valueSpec.Names) != len(valueSpec.Values) {
						continue
					}
					for index, name := range valueSpec.Names {
						variable, ok := r.pass.TypesInfo.Defs[name].(*types.Var)
						if !ok || r.noRows[objectKey(variable)] || !isErrorType(variable.Type()) {
							continue
						}
						origins := sink.Origins(valueSpec.Values[index])
						if len(origins) > 0 && !slices.ContainsFunc(origins, func(o program.Origin) bool { return !r.originNoRows(o) }) {
							r.noRows[objectKey(variable)], changed = true, true
						}
					}
				}
			}
		}
	}
}

// originNoRows reports whether o is pgx.ErrNoRows or an error initialized from it, or one of
// those wrapped.
func (r *reader) originNoRows(o program.Origin) bool {
	switch o.Kind {
	case program.ReadVar:
		return r.noRows[o.Name]
	case program.ReadEither:
		return !slices.ContainsFunc(o.Of, func(each program.Origin) bool { return !r.originNoRows(each) })
	}
	return false
}

// sinkMade is each refusal n's own body makes at a sink: each status its WritesStatus sites
// write, each status or code it passes a function that writes it, each error it hands a writer
// that the census does not follow to where it was made, and the not-found of each pgx read of one
// row of its own whose error reaches a writer (read; readAnswered).
func (r *reader) sinkMade(n *node) []made {
	var refusals []made
	add := func(at token.Pos, codes []code, read bool, cut []string, by *node) {
		var kept []code
		for _, each := range codes {
			if each.refuses() || each.redirects() {
				kept = unionCodes(kept, []code{each})
			}
		}
		if len(kept) == 0 {
			return
		}
		for index, held := range refusals {
			if held.at == at && held.read == read && slices.Equal(held.cut, cut) && held.by == by {
				refusals[index].codes = unionCodes(held.codes, kept)
				return
			}
		}
		refusals = append(refusals, made{at: at, codes: kept, param: -1, sink: true, read: read, cut: cut, by: by})
	}
	for _, site := range r.statusSites(n) {
		codes, _ := r.siteWrites(n, site)
		add(site.at, codes, false, nil, nil)
	}
	for _, c := range n.calls {
		at := token.NoPos
		if c.expr != nil {
			at = c.expr.Pos()
		}
		if !r.atSite(n, c) {
			var codes []code
			for _, callee := range c.callees {
				for _, f := range r.forwards[callee] {
					more, _ := r.passedTo(n, c, f)
					codes = unionCodes(codes, more)
				}
			}
			add(at, codes, false, nil, nil)
		}
		if n.api {
			for _, leaf := range r.leavesAt(n, c) {
				cut := slices.Sorted(slices.Values(leaf.cut))
				codes := r.errorCodes(leaf)
				if leaf.calledBack {
					codes = unionCodes(codes, r.madeCodes(leaf))
				}
				add(at, codes, false, cut, nil)
			}
		}
	}
	for _, read := range r.answered[n] {
		add(read.at, r.notFound, true, slices.Sorted(slices.Values(read.cut)), read.by)
	}
	return refusals
}

// madeCodes is the codes of the refusal the census counts where leaf, a mapped sentinel or a
// built error of a mapped type, is made; none for any other leaf.
func (r *reader) madeCodes(leaf value) []code {
	switch leaf.kind {
	case program.ReadVar:
		return r.refusalVars[leaf.name]
	case program.ReadBuilt:
		return r.mappedTypes[leaf.name]
	}
	return nil
}

// stopReturns is what a Holds stop of n holds besides its refusals: each origin the follow reaches
// from an error n returns, beneath it, that errorCodes reads as an unread code, as "<function>
// returns <origin>" by the function whose own body holds it. The stop's list holds the refusals
// built beneath it, and not an error loaded there, which another route's path can build.
func (r *reader) stopReturns(n *node) map[string]int {
	items := map[string]int{}
	for _, leaf := range r.returnedLeaves(n) {
		if !leaf.forwarding() && len(r.errorCodes(leaf)) > 0 {
			items[heldName(leaf.in)+" returns "+unreadText(leaf)] = 1
		}
	}
	return items
}

// returnedNotFounds is each read of one row whose not-found the follow reaches from an error n
// returns, by where it is read: the not-founds that reach a writer through n, whatever function
// hands the writer n's error. A Scan of a row n is given is such a read too: the read keeps the
// place of its Scan wherever a call of n gives the row (rowAt).
func (r *reader) returnedNotFounds(n *node) map[readPlace]bool {
	places := map[readPlace]bool{}
	for _, leaf := range r.returnedLeaves(n) {
		if leaf.kind == program.ReadNotFound || leaf.kind == program.ReadRowParam {
			places[readPlace{leaf.in, leaf.at}] = true
		}
	}
	return places
}

// returnedLeaves is each origin the follow reaches from each error or code result n returns:
// package api's results of an error type, another package's results its summary keeps.
func (r *reader) returnedLeaves(n *node) []value {
	var results []int
	switch {
	case n.api:
		var signature *types.Signature
		if n.object != nil {
			signature = n.object.Signature()
		} else if n.lit != nil {
			signature, _ = r.pass.TypesInfo.TypeOf(n.lit).(*types.Signature)
		}
		if signature != nil {
			for index := range signature.Results().Len() {
				if isErrorType(signature.Results().At(index).Type()) {
					results = append(results, index)
				}
			}
		}
	case n.fn != nil:
		for _, returned := range n.fn.Function.Returns {
			results = append(results, returned.Result)
		}
	}
	var leaves []value
	for _, index := range results {
		for _, from := range r.returnsOf(n, index) {
			leaves = append(leaves, r.follow(n, from, map[followKey]bool{})...)
		}
	}
	return leaves
}

// staleServeHTTP is the fault of each call Census.ServeHTTP names that the program does not hold:
// a function it does not hold, or one with no ServeHTTP site of that ordinal.
func (c *checker) staleServeHTTP(table Census) []finding {
	var faults []finding
	for key := range table.ServeHTTP {
		held := false
		for _, n := range c.named[key.Function] {
			held = held || slices.ContainsFunc(c.statusSites(n), func(site statusSite) bool { return site.key == key })
		}
		if !held {
			faults = append(faults, c.staleAt(key.Function, checkStop, "Census.ServeHTTP names its ServeHTTP call "+strconv.Itoa(key.Ordinal)+
				", which it does not make: point the entry at the call it names"))
		}
	}
	slices.SortFunc(faults, func(x, y finding) int { return strings.Compare(x.message, y.message) })
	return faults
}
