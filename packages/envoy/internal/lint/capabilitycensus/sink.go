package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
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
