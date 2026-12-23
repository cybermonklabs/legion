package capabilitycensus

import (
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// What a call is to the walk of the writes: a write that is no SQL, a call of a Deps field
// (Census.Calls), a statement, read from package api's syntax or another package's summary, and a
// call outside the module, which passes only as Census.ResultOnly, Census.ThirdParty or
// Census.OutboundReads names it, entering the methods of the module it runs (runHanded).

// nonSQLWrite reports whether a call of name, path.recv.method, is a write that is no SQL, which
// it judges at the call and does not enter: a method of docs.Service, the ledger's Queue and a
// graphstore writer. A walk of the tables enters each, to read the statements it sends.
func (w *writesWalk) nonSQLWrite(n *node, at place, name, path, recv, method string) bool {
	if w.mode == tablesWalk {
		return false
	}
	switch {
	case path == docsPath && recv == "Service":
		if _, read := w.table.DocsReads[name]; !read {
			w.report(n, at, "it calls "+name+", a method of docs.Service that Census.DocsReads does not name as a read, so the capability route may write through it",
				"read through a method the list names, with why it writes nothing, or move the call out of the judge's path")
		}
		return true
	case path == docsPath && recv == "Ledger" && method == "Queue":
		w.report(n, at, "it calls "+name+", which queues a document write for the ledger's write phase", "the capability route writes nothing, so move the call out of the judge's path")
		return true
	case path == graphstorePath && recv == "" && slices.Contains(graphstoretest.WriteFunctions(), method):
		w.report(n, at, "it calls "+name+", a graphstore writer", "the capability route writes nothing, so move the call out of the judge's path")
		return true
	}
	return false
}

// outboundRead reports whether name, a function of the module, is an outbound read
// Census.OutboundReads names, which the walk passes and does not enter.
func (w *writesWalk) outboundRead(name string) bool {
	_, read := w.table.OutboundReads[name]
	return read
}

// unkeptCalls judges, at where in n, each call outside the module that ref, a function of the
// module no summary keeps, runs, which n's call of it runs through it (program.Package.Unkept);
// name is ref as the census names it. Such a function sends no statement and calls nothing the
// summaries keep, so the walk has nothing else to read of it. listed is false where neither
// Package.Unkept nor Package.Idle lists ref.
func (w *writesWalk) unkeptCalls(n *node, where place, ref program.Ref, name string) (listed bool) {
	if w.unkept == nil {
		w.unkept, w.idle = map[program.Ref][]outsideCall{}, map[program.Ref]bool{}
		for _, pkg := range w.c.prog.Packages {
			for _, fn := range pkg.Unkept {
				key := program.Ref{Path: pkg.Path, Name: fn.Name}
				for _, call := range fn.Calls {
					w.unkept[key] = append(w.unkept[key], outsideIn(pkg, call))
				}
			}
			for _, fn := range pkg.Idle {
				w.idle[program.Ref{Path: pkg.Path, Name: fn}] = true
			}
		}
	}
	for _, call := range w.unkept[ref] {
		if _, _, statement := outsideStatement(call); statement {
			w.report(n, where, "it calls "+name+", which runs "+call.String()+", a statement the program summary keeps no text of, so the walk of the "+
				"capability route's writes cannot judge it", "send it from a function of the module with a constant")
			continue
		}
		w.outside(n, where, call, name)
	}
	return len(w.unkept[ref]) > 0 || w.idle[ref]
}

// depsCall reads x as a call of a method or a func value of a field of package api's Deps: the
// field, and the form its site is keyed by, the method's or the field's name.
func (w *writesWalk) depsCall(x *ast.CallExpr) (*types.Var, string, bool) {
	info := w.c.pass.TypesInfo
	selector, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil, "", false
	}
	selection, ok := info.Selections[selector]
	if !ok {
		return nil, "", false
	}
	if field, ok := selection.Obj().(*types.Var); ok && selection.Kind() == types.FieldVal && w.depsField(field) {
		return field, field.Name(), true
	}
	if selection.Kind() != types.MethodVal {
		return nil, "", false
	}
	inner, ok := ast.Unparen(selector.X).(*ast.SelectorExpr)
	if !ok {
		return nil, "", false
	}
	held, ok := info.Selections[inner]
	if !ok || held.Kind() != types.FieldVal {
		return nil, "", false
	}
	field, ok := held.Obj().(*types.Var)
	if !ok || !w.depsField(field) {
		return nil, "", false
	}
	return field, selection.Obj().Name(), true
}

// depsField reports whether field is a field of package api's Deps.
func (w *writesWalk) depsField(field *types.Var) bool {
	name, ok := w.c.pass.Pkg.Scope().Lookup(depsType).(*types.TypeName)
	if !ok {
		return false
	}
	fields, ok := name.Type().Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for index := range fields.NumFields() {
		if fields.Field(index) == field {
			return true
		}
	}
	return false
}

// depsRule judges a call of a Deps field at key: main wires each field in, so the program cannot
// tell what it runs, and only Census.Calls passes it, as a read or followed into implementations
// the program holds.
func (w *writesWalk) depsRule(n *node, x *ast.CallExpr, field *types.Var, key SiteKey) {
	at := place{at: x.Pos()}
	what := "Deps." + field.Name()
	if key.Form != field.Name() {
		what += "." + key.Form
	}
	entry, named := w.table.Calls[key]
	w.called[key] = named
	switch {
	case !named:
		w.report(n, at, "it calls "+what+", a field of Deps main wires in, which Census.Calls names neither a read nor followed into its implementations, "+
			"so the capability route may write through it", "move the call out of the judge's path, or name it with why it writes nothing")
	case entry.Read:
	default:
		for _, name := range entry.Followed {
			implementations := slices.DeleteFunc(slices.Clone(w.c.named[name]), func(each *node) bool { return !each.api && each.fn == nil })
			if len(implementations) == 0 {
				w.report(n, at, "it calls "+what+", which Census.Calls follows into "+name+", a function outside package api's closure, so the walk cannot judge it",
					"name the call a read, with why it writes nothing, or move it out of the judge's path")
				continue
			}
			for _, implementation := range implementations {
				w.edge(implementation, writeSite{caller: n, at: at, expr: x})
			}
		}
	}
}

// statementCall reads x, a call of fn, as a statement: what it does, and the argument that holds
// its SQL (-1 for none). A statement method is one of a statement receiver, or a pgx function
// that begins a transaction, or the queue of a pgx batch, whose SQL its send sends.
func statementCall(fn *types.Func, x *ast.CallExpr) (statementKind, int, bool) {
	path := fn.Pkg().Path()
	recv := fn.Signature().Recv()
	if recv == nil {
		if strings.HasPrefix(path, pgxModule) && (fn.Name() == "BeginFunc" || fn.Name() == "BeginTxFunc") {
			return begins, -1, true
		}
		return 0, 0, false
	}
	if path == pgxModule && methodType(fn) == "Batch" && fn.Name() == "Queue" {
		return sendsSQL, 0, len(x.Args) > 0
	}
	if !slices.Contains(statementMethods, fn.Name()) || !statementReceiver(fn) {
		return 0, 0, false
	}
	params := fn.Signature().Params()
	if params.Len() == 0 || types.TypeString(params.At(0).Type(), nil) != "context.Context" {
		return 0, 0, false
	}
	switch fn.Name() {
	case "Exec", "Query", "QueryRow":
		if params.Len() < 2 || !isStringType(params.At(1).Type()) || len(x.Args) < 2 {
			return 0, 0, false
		}
		return sendsSQL, 1, true
	case "Begin", "BeginCurrent", "BeginTx", "BeginFunc":
		return begins, -1, true
	case "Commit":
		return commits, -1, true
	case "Rollback":
		return rollsBack, -1, true
	case "CopyFrom":
		return copies, -1, true
	case "SendBatch":
		return sendsBatch, -1, true
	}
	return 0, 0, false
}

// statementReceiver reports whether fn, a method, is a statement receiver's: one of a type
// outside the module, of an interface, or of program.DatabaseReceivers.
func statementReceiver(fn *types.Func) bool {
	recv := fn.Signature().Recv().Type()
	return !report.InModule(fn.Pkg().Path()) || types.IsInterface(recv) || slices.Contains(program.DatabaseReceivers, namedKey(recv))
}

func isStringType(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

// syntaxStatement reads x, a statement an api function n sends, at key, and enters what pgx runs
// there (runStatement): on its arguments where it hands any past its SQL, or copies rows.
func (w *writesWalk) syntaxStatement(n *node, x *ast.CallExpr, fn *types.Func, kind statementKind, sql int, key SiteKey) {
	statement := writeStatement{fn: n, at: place{at: x.Pos()}, key: key, kind: kind, recv: onOther, sql: -1}
	if selector, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && fn.Signature().Recv() != nil {
		receiver := w.argOf(n, selector.X)
		switch {
		case receiver.tx:
			statement.recv = onTx
		case receiver.param >= 0:
			statement.recv = receiver.param
		}
	}
	statement.admitted = kind == begins && x == w.begin
	if sql >= 0 {
		text := w.argOf(n, x.Args[sql])
		statement.sql = text.param
		statement.text, statement.known, statement.texts = text.text, text.known, text.texts
	}
	w.statements = append(w.statements, statement)
	w.runStatement(n, statement.at, kind == copies || sql >= 0 && len(x.Args) > sql+1)
}

// readSummary reads a function of another package from its summary: each call it keeps, each
// statement it sends, entering what pgx runs there (runStatement), on arguments wherever it sends
// SQL or copies rows, since a summary keeps no count of a statement's arguments, each call outside
// the module it runs (program.Function.Outside), each graphstore writer it calls, and each literal
// its body holds.
func (w *writesWalk) readSummary(n *node) {
	fn := n.fn
	type held struct {
		at     program.Pos
		method string
		write  writeStatement
	}
	var statements []held
	statementAt := map[program.Pos]bool{}
	add := func(at program.Pos, method string, statement writeStatement) {
		statementAt[at] = true
		statements = append(statements, held{at: at, method: method, write: statement})
		w.runStatement(n, statement.at, statement.kind == sendsSQL || statement.kind == copies)
	}
	for _, pool := range fn.Function.Pools {
		if !slices.Contains(program.DatabaseReceivers, pool.Receiver) || !report.InModule(pool.Receiver[:strings.LastIndex(pool.Receiver, ".")]) {
			continue
		}
		statement := writeStatement{fn: n, at: placeOf(n, pool.At), recv: onOther, sql: -1}
		switch pool.Method {
		case "Exec", "Query", "QueryRow":
			if pool.SQL == nil {
				continue
			}
			statement.sql, statement.text, statement.known, statement.texts = pool.SQL.Param, pool.SQL.Text, pool.SQL.Known, w.constants(pool.SQL.Texts, pool.SQL.TextVars)
		case "Begin", "BeginCurrent", "BeginTx", "BeginFunc":
			statement.kind = begins
		case "CopyFrom":
			statement.kind = copies
		default:
			continue
		}
		add(pool.At, pool.Method, statement)
	}
	for _, sent := range fn.Function.Interfaces {
		method := fn.Package.Strings[sent.Method]
		statement := writeStatement{fn: n, at: placeOf(n, sent.At), recv: onOther, sql: sent.SQL.Param, text: sent.SQL.Text, known: sent.SQL.Known,
			texts: w.constants(sent.SQL.Texts, sent.SQL.TextVars)}
		if sent.Receiver >= 0 {
			statement.recv = sent.Receiver
		}
		add(sent.At, method[strings.LastIndex(method, ".")+1:], statement)
	}
	values := map[program.Pos]bool{}
	for _, call := range fn.Function.Outside {
		at := placeOf(n, call.At)
		outside := outsideIn(fn.Package, call)
		if call.Kind == program.OutsideValue {
			values[call.At] = true
		}
		via := ""
		if call.Via > 0 {
			ref := fn.Package.Refs[call.Via-1]
			via = ref.Path + "." + ref.Name
		}
		switch kind, sql, ok := outsideStatement(outside); {
		case !ok:
			w.outside(n, at, outside, via)
		case statementAt[call.At]:
		case kind == sendsSQL && (call.SQL == nil || via != ""):
			w.report(n, at, "it calls "+outside.String()+", which sends a statement whose SQL the program summary keeps no text of, so the walk of the "+
				"capability route's writes cannot judge it", "send it from a function of the module with a constant")
		default:
			statement := writeStatement{fn: n, at: at, kind: kind, recv: onOther, sql: sql}
			if kind == sendsSQL {
				statement.sql, statement.text, statement.known, statement.texts = call.SQL.Param, call.SQL.Text, call.SQL.Known, w.constants(call.SQL.Texts, call.SQL.TextVars)
				if call.Receiver >= 0 {
					statement.recv = call.Receiver
				}
			}
			add(call.At, outside.name, statement)
		}
	}
	for _, site := range fn.Calls {
		at := placeOf(n, site.Call.At)
		call := writeSite{caller: n, at: at, site: site}
		for _, handed := range site.Handed {
			w.edge(w.c.nodes[handed], writeSite{caller: n, at: at, site: site, passed: true})
		}
		for _, passed := range site.Passed {
			w.edge(w.c.nodes[passed], writeSite{caller: n, at: at, site: site, passed: true})
		}
		method := site.Callee.Name[strings.LastIndex(site.Callee.Name, ".")+1:]
		recv := ""
		if before, _, isMethod := strings.Cut(site.Callee.Name, "."); isMethod {
			recv = before
		}
		module := report.InModule(site.Callee.Path)
		switch {
		case slices.Contains(statementMethods, method) && (!module || slices.Contains(program.DatabaseReceivers, site.Callee.Path+"."+recv)):
		case slices.Contains(statementMethods, method) && site.Call.Names.Interface > 0:
			if kind, ok := transactionMethods[method]; ok {
				add(site.Call.At, method, writeStatement{fn: n, at: at, kind: kind, recv: onOther, sql: -1})
			} else if !statementAt[site.Call.At] && method != "SendBatch" {
				w.report(n, at, "it calls "+site.Name+", which sends a statement whose SQL the program summary keeps no text of, so the walk of the capability "+
					"route's writes cannot judge it", "send it through an interface with no Commit, or on a pool")
			}
		case site.Call.Names.Interface > 0 && !module:
			w.implementations(site, call)
		case site.Call.Names.Interface > 0:
			w.moduleInterface(n, at, site, call, site.Name)
		case site.Call.Names.Func != 0:
			if !w.nonSQLWrite(n, at, site.Name, site.Callee.Path, recv, method) && !w.outboundRead(site.Name) {
				w.implementations(site, call)
			}
		case values[site.Call.At], builtinCall(site):
		default:
			w.throughCall(n, at, call, site.Call.Arity)
		}
	}
	slices.SortFunc(statements, func(x, y held) int {
		if x.at.Line != y.at.Line {
			return x.at.Line - y.at.Line
		}
		return x.at.Column - y.at.Column
	})
	forms := map[string]int{}
	for _, each := range statements {
		forms[each.method]++
		each.write.key = SiteKey{Function: n.name, Form: each.method, Ordinal: forms[each.method]}
		w.statements = append(w.statements, each.write)
	}
	for _, write := range fn.Function.StoreWrites {
		w.report(n, placeOf(n, write.At), "it calls graphstore's "+write.Name+", a graphstore writer", "the capability route writes nothing, so move the call out of the judge's path")
	}
	for _, literal := range w.c.held[fn] {
		w.edge(w.c.nodes[literal], writeSite{caller: n, at: placeOf(n, literal.Function.At), passed: true})
	}
}

// builtinCall reports whether site, a call a summary keeps that names no function, calls a builtin
// of the language: the summary keeps one that is handed a func value, such as append(steps, step),
// whose builtin runs no code of the module.
func builtinCall(site *program.CallSite) bool {
	_, builtin := types.Universe.Lookup(site.Call.Expr).(*types.Builtin)
	return builtin
}

// outsideIn is call, a call outside the module pkg's summary keeps, as the walk names it.
func outsideIn(pkg *program.Package, call program.OutsideCall) outsideCall {
	ref := pkg.Refs[call.Callee]
	held := outsideCall{path: ref.Path, name: ref.Name}
	switch call.Kind {
	case program.OutsideValue:
		held.recv, held.name, held.value = ref.Name, "", true
	case program.OutsideMethod, program.OutsidePointerMethod, program.OutsideInterface:
		held.recv, held.name, _ = strings.Cut(ref.Name, ".")
		held.pointer = call.Kind == program.OutsidePointerMethod
		held.iface = call.Kind == program.OutsideInterface
	}
	if call.Within > 0 {
		within := pkg.Refs[call.Within-1]
		held.within = within.Path + "." + within.Name[:strings.LastIndex(within.Name, ".")]
	}
	if call.Arg > 0 {
		held.arg = pkg.Strings[call.Arg-1]
	}
	held.handedTypes, held.handedInterfaces = pkg.StringsOf(call.HandedTypes), pkg.StringsOf(call.HandedInterfaces)
	return held
}

// outsideStatement reads call, a call outside the module, as a statement, as statementCall reads
// one from the syntax: what it does and the argument that holds its SQL. A QueuedQuery's Exec,
// Query and QueryRow send nothing: each registers the function that reads the result of the
// statement Batch.Queue queued, which the walk follows as a function handed to the call.
func outsideStatement(call outsideCall) (statementKind, int, bool) {
	switch {
	case !strings.HasPrefix(call.path, pgxModule) && !call.iface && call.recv == "":
		return 0, 0, false
	case call.recv == "" && (call.name == "BeginFunc" || call.name == "BeginTxFunc"):
		return begins, -1, strings.HasPrefix(call.path, pgxModule)
	case call.path == pgxModule && call.recv == "Batch" && call.name == "Queue":
		return sendsSQL, 0, true
	case call.path == pgxModule && call.recv == "QueuedQuery":
		return 0, 0, false
	case call.recv == "" || !slices.Contains(statementMethods, call.name):
		return 0, 0, false
	}
	switch call.name {
	case "Exec", "Query", "QueryRow":
		return sendsSQL, 1, true
	case "CopyFrom":
		return copies, -1, true
	case "SendBatch":
		return 0, 0, false
	}
	kind := transactionMethods[call.name]
	return kind, -1, true
}

// outsideCall is a call outside the module: of a function of path (name), of a method of its type
// recv (pointer marks a pointer receiver's, iface an interface's), or through a value of its func
// type recv (value); arg is its first argument where that is a constant, as go/constant writes it,
// and within, for a method of an interface, the named interface of the call's operand,
// "<path>.<name>", where that embeds recv (program.OutsideCall's Within). handedTypes and
// handedInterfaces are what it hands that can hold a value of the module (program.Handed): the
// type of each value of the module, and the method names of each interface. forwarded is each
// parameter of the function making it that it hands (handing), and forwardedTypes and
// forwardedInterfaces are what those parameters' types can hold.
type outsideCall struct {
	path, recv, name, arg, within       string
	handedTypes, handedInterfaces       []string
	forwarded                           []int
	forwardedTypes, forwardedInterfaces []string
	pointer, iface, value               bool
}

// forwardUse is a call outside the module n makes at where that hands a parameter of n
// (outsideCall.forwarded).
type forwardUse struct {
	n     *node
	where place
	call  outsideCall
}

// handing is call with what x, a call of n's syntax of a function, a method or a func value of the
// signature sig, as its declaration writes it, hands (program.Handed). An argument that names a
// parameter of n its body never assigns is forwarded instead, outside the walk beneath an entry of
// Census.ValueMethods, which enters nothing a call runs: it hands what each call of n passes there
// (forward), not every value its type can hold.
func (w *writesWalk) handing(n *node, call outsideCall, x *ast.CallExpr, sig *types.Signature) outsideCall {
	info := w.c.pass.TypesInfo
	own, forwarded := *x, *x
	own.Args, forwarded.Args = slices.Clone(x.Args), make([]ast.Expr, len(x.Args))
	for at, argument := range x.Args {
		forwarded.Args[at] = &ast.BadExpr{}
		if param := w.paramOf(n, argument); param >= 0 && w.mode != valueWalk {
			call.forwarded = append(call.forwarded, param)
			own.Args[at], forwarded.Args[at] = &ast.BadExpr{}, argument
		}
	}
	call.handedTypes, call.handedInterfaces = program.Handed(info, &own, sig)
	if len(call.forwarded) > 0 {
		call.forwardedTypes, call.forwardedInterfaces = program.Handed(info, &forwarded, sig)
	}
	return call
}

// formatsArguments are the keys of methodsRun whose functions run the methods their entries list
// of the values handed to them as arguments alone, as fmt formats each value it is handed.
var formatsArguments = map[string]bool{"fmt": true}

// formats reports whether call, outside the walk beneath an entry of Census.ValueMethods, is a
// function each entry of methodsRun for it narrows to the methods of its arguments
// (formatsArguments): it runs a method of the module only where an argument can hold a value of
// the module, as handing reads it.
func (w *writesWalk) formats(call outsideCall) bool {
	if w.mode == valueWalk || call.recv != "" || call.value {
		return false
	}
	met := false
	for _, key := range call.keys() {
		if _, narrowed := methodsRun[key]; narrowed {
			if !formatsArguments[key] {
				return false
			}
			met = true
		}
	}
	return met
}

// forward enters, at n's call of call at where, what call runs of the values of the module the
// parameters of n it hands hold (outsideCall.forwarded), as runHanded enters what it hands itself:
// at each call of n the walk met, and at each it meets later (edge), what that call passes there;
// where the census reads no argument there, what the parameters' types can hold. A call whose
// methods methodsRun narrows runs those whatever it is handed (runHanded), but one that formats
// its arguments.
func (w *writesWalk) forward(n *node, where place, call outsideCall, formats bool) {
	narrowed := slices.ContainsFunc(call.keys(), func(key string) bool { _, narrowed := methodsRun[key]; return narrowed })
	if len(call.forwarded) == 0 || narrowed && !formats {
		return
	}
	use := forwardUse{n: n, where: where, call: call}
	w.forwards[n] = append(w.forwards[n], use)
	sites := slices.Clone(w.sites[n])
	if len(sites) == 0 {
		sites = []writeSite{{passed: true}}
	}
	for _, site := range sites {
		w.runForward(use, site)
	}
}

// runForward enters use at site, a call of use's function (forward).
func (w *writesWalk) runForward(use forwardUse, site writeSite) {
	held, ifaces, ok := w.passedAt(use.n, site, use.call.forwarded)
	if !ok {
		held, ifaces = use.call.forwardedTypes, use.call.forwardedInterfaces
	}
	if len(held) == 0 && len(ifaces) == 0 {
		return
	}
	passed := use.call
	passed.handedTypes, passed.handedInterfaces, passed.forwarded = held, ifaces, nil
	w.runHanded(use.n, use.where, passed)
}

// passedAt is what site, a call of n, passes at params, parameters of n, that can hold a value of
// the module, as program.Handed reads a call; false where the census reads no argument there: code
// outside the module runs n, a summary keeps the call, or the call spreads one call's results over
// n's parameters.
func (w *writesWalk) passedAt(n *node, site writeSite, params []int) (held, ifaces []string, ok bool) {
	info := w.c.pass.TypesInfo
	var sig *types.Signature
	switch {
	case n.object != nil:
		sig = n.object.Signature()
	case n.lit != nil:
		sig, _ = info.TypeOf(n.lit).(*types.Signature)
	}
	if sig == nil || site.passed || site.expr == nil || site.shift > len(site.expr.Args) {
		return nil, nil, false
	}
	args := site.expr.Args[site.shift:]
	if len(args) == 1 {
		if _, spread := info.TypeOf(args[0]).(*types.Tuple); spread {
			return nil, nil, false
		}
	}
	last := sig.Params().Len() - 1
	passed := &ast.CallExpr{Fun: &ast.BadExpr{}, Args: make([]ast.Expr, len(args)), Ellipsis: site.expr.Ellipsis}
	for at, argument := range args {
		passed.Args[at] = &ast.BadExpr{}
		if slices.Contains(params, at) || sig.Variadic() && at >= last && slices.Contains(params, last) {
			passed.Args[at] = argument
		}
	}
	held, ifaces = program.Handed(info, passed, sig)
	return held, ifaces, true
}

func outsideOf(fn *types.Func) outsideCall {
	call := outsideCall{path: fn.Pkg().Path(), name: fn.Name()}
	if recv := fn.Signature().Recv(); recv != nil {
		t := recv.Type()
		if pointer, ok := t.(*types.Pointer); ok {
			call.pointer, t = true, pointer.Elem()
		}
		call.iface = types.IsInterface(t)
		if named := namedOf(t); named != nil {
			call.recv = named.Obj().Name()
		}
	}
	return call
}

func (o outsideCall) String() string {
	name := o.path
	if o.recv != "" {
		name += "." + o.recv
	}
	if o.name != "" {
		name += "." + o.name
	}
	return name
}

// keys are the entries of Census.ResultOnly that name o: its package, its function, its type
// where o is a value method's, an interface method's or a call through a value, its method, its
// function with its constant first argument ("runtime.GOMAXPROCS(0)"), and the interface of the
// operand and its method there.
func (o outsideCall) keys() []string {
	keys := []string{o.path, o.String()}
	if o.recv != "" && !o.pointer {
		keys = append(keys, o.path+"."+o.recv)
	}
	if o.arg != "" {
		keys = append(keys, o.String()+"("+o.arg+")")
	}
	if o.within != "" {
		keys = append(keys, o.within, o.within+"."+o.name)
	}
	return keys
}

// outside judges a call outside the module, at where in n, run through via where a function of the
// module the program does not keep runs it: one the walk does not pass reports (passes); one it
// passes that Census.ThirdParty names is followed into each implementation of the module its entry
// follows, and each runs what it runs of the values of the module it is handed (runHanded) and of
// those the parameters of n it hands hold (forward); one that formats its arguments, only where it
// hands a value that can hold one of the module's (formats).
func (w *writesWalk) outside(n *node, where place, call outsideCall, via string) {
	if !w.passes(n, call, via) {
		through := ""
		if via != "" {
			through = " through " + via
		}
		if w.mode == valueWalk {
			w.items[n.name+" calls "+call.String()+through]++
			return
		}
		w.report(n, where, "it calls "+call.String()+through+", outside the module, which Census.ResultOnly does not name as computing only its result nor "+
			"Census.ThirdParty or Census.OutboundReads as a read, so the capability route may write through it", "move the call out of the judge's path, or name it with why it writes nothing")
		return
	}
	if entry, read := w.table.ThirdParty[call.String()]; read && !pgxRead(call) {
		for _, name := range entry.Followed {
			implementations := slices.DeleteFunc(slices.Clone(w.c.named[name]), func(each *node) bool { return !each.api && each.fn == nil })
			for _, implementation := range implementations {
				w.edge(implementation, writeSite{caller: n, at: where, passed: true})
			}
			if len(implementations) > 0 {
				continue
			}
			if refs := w.c.listedRefs(name); len(refs) > 0 {
				for _, ref := range refs {
					w.unkeptCalls(n, where, ref, name)
				}
				continue
			}
			w.report(n, where, "it calls "+call.String()+", which Census.ThirdParty follows into "+name+", a function outside package api's closure, so the walk "+
				"cannot judge what the call runs", "name the implementation main hands it, or move the call out of the judge's path")
		}
		for _, name := range entry.FollowedInterfaces {
			for _, method := range w.moduleImplementations(name) {
				w.enterDeclared(n, where, method, func(callee *node) { w.edge(callee, writeSite{caller: n, at: where, passed: true}) })
			}
		}
	}
	formats := w.formats(call)
	if !formats || len(call.handedTypes) > 0 || len(call.handedInterfaces) > 0 {
		w.runHanded(n, where, call)
	}
	w.forward(n, where, call, formats)
}

// passes reports whether the walk passes call, made in n or through via: a read of pgx's that
// pgxReads names by its exact name, a route's read of its request and write of its answer, a call
// of the standard library Census.ResultOnly names, by itself or in the function that makes it
// ("<function> <call>"), a function literal's call counting as its declaring function's, one
// Census.ThirdParty names by its exact name, and one Census.OutboundReads names.
func (w *writesWalk) passes(n *node, call outsideCall, via string) bool {
	scope := n.function()
	if via != "" {
		scope = via
	}
	named := func(key string) bool {
		_, plain := w.table.ResultOnly[key]
		_, scoped := w.table.ResultOnly[scope+" "+key]
		return plain || scoped
	}
	_, thirdParty := w.table.ThirdParty[call.String()]
	_, outbound := w.table.OutboundReads[call.String()]
	return pgxRead(call) || call.path == "net/http" && slices.Contains(answerTypes, call.recv) ||
		standardLibrary(call.path) && slices.ContainsFunc(call.keys(), named) || thirdParty || outbound
}

// pgxRead reports whether call is a read of pgx's that pgxReads names by its exact name.
func pgxRead(call outsideCall) bool {
	return strings.HasPrefix(call.path, pgxModule) && slices.Contains(pgxReads, call.String())
}

// enterDeclared walks fn, a function of the module that n's call at where runs: its body where
// package api's syntax or a summary holds it, through edge, and otherwise what it runs outside the
// module, where its package's summary lists it as not kept (program.Package.Unkept,
// program.Package.Idle).
func (w *writesWalk) enterDeclared(n *node, where place, fn *types.Func, edge func(callee *node)) {
	callee := w.c.nodeOf(fn)
	if callee.api || callee.fn != nil {
		edge(callee)
		return
	}
	name := funcName(fn)
	ref := program.Ref{Path: fn.Pkg().Path(), Name: name[strings.Index(name, ".")+1:]}
	if !w.c.listed(ref) {
		w.report(n, where, "it runs "+name+", which no summary keeps or lists as not kept, so the walk cannot judge what it runs",
			"move the call out of the judge's path")
		return
	}
	w.unkeptCalls(n, where, ref, name)
}

// statementKey and argumentsKey key what pgx runs at a statement (statementRuns) and on the
// arguments a statement hands it (argumentRuns) among the walk's ran keys, and name each in a
// Census.ValueMethods entry's items ("<function> runs the methods <key> runs").
const (
	statementKey = "a pgx statement"
	argumentsKey = "the encoding of a pgx statement's arguments"
)

// runStatement enters, at the first statement the walk meets, the tracer methods pgx runs at every
// statement (statementRuns), and at the first that hands it arguments, which arguments marks,
// what pgx runs on them as it encodes them (argumentRuns), each as runList does.
func (w *writesWalk) runStatement(n *node, where place, arguments bool) {
	w.runList(n, where, statementKey, statementRuns)
	if arguments {
		w.runList(n, where, argumentsKey, argumentRuns)
	}
}

// runList enters, at a call of n's at where, the first for key, each method of the program's
// non-test code that methods names, declared or reached through an embedded type: the call runs
// those methods of the values it is handed, which the census cannot tell, so the walk enters every
// one, one through an interface as runTypedMethods does, and none Census.ValueMethods names. A
// method no summary keeps is judged by what its package's summary lists it as running
// (unkeptCalls). Beneath an entry of Census.ValueMethods (valueWalk) the walk enters none, and
// makes an item of the call: the walk of the capability route enters them where a call of its own
// runs them, and the item shows a call beneath the entry that runs others.
func (w *writesWalk) runList(n *node, where place, key string, methods []runMethod) {
	if len(methods) == 0 || w.ran[key] {
		return
	}
	w.ran[key] = true
	if w.mode == valueWalk {
		w.items[n.name+" runs the methods "+key+" runs"]++
		return
	}
	w.runNamed(n, where, methods)
}

// runNamed enters, at a call of n's at where, each method of the program's non-test code that
// methods names (runList): by its name alone where the walk holds no interface for it
// (resolveRuns), by its name and the interface's signature where the call tests a value it is
// handed as any against the interface (runMethod.asserted), and through the gate otherwise.
func (w *writesWalk) runNamed(n *node, where place, methods []runMethod) {
	site := writeSite{caller: n, at: where, passed: true, byValue: true}
	for _, each := range w.c.all {
		name := w.methodName(each)
		if name != "" && slices.ContainsFunc(methods, func(method runMethod) bool {
			iface := w.c.written.through[method]
			return method.name == name && (iface == nil || method.asserted && w.signed(each, iface, name))
		}) {
			w.edge(each, site)
		}
	}
	for _, method := range methods {
		if iface := w.c.written.through[method]; iface != nil && !method.asserted {
			w.runTypedMethods(site, iface, method.name)
		}
	}
	for _, pkg := range w.c.prog.Packages {
		if pkg.Path == apiPath || !w.c.productionPath(pkg.Path) {
			continue
		}
		for _, fn := range pkg.Unkept {
			recv, name, isMethod := strings.Cut(fn.Name, ".")
			if isMethod && slices.ContainsFunc(methods, func(method runMethod) bool {
				iface := w.c.written.through[method]
				return method.name == name && (iface == nil || w.typedSigned(pkg.Path, recv, iface, name))
			}) {
				w.unkeptCalls(n, where, program.Ref{Path: pkg.Path, Name: fn.Name}, pkg.Name+"."+fn.Name)
			}
		}
	}
}

// methodName is the name of n where n is a declared method of the program's non-test code, "" for
// any other function.
func (w *writesWalk) methodName(n *node) string {
	switch {
	case n.api && n.object != nil && n.object.Signature().Recv() != nil:
		return n.object.Name()
	case !n.api && n.fn != nil && n.fn.Function.Receiver != "" && n.fn.Package.Path != apiPath && w.c.productionPath(n.fn.Package.Path):
		return n.fn.Function.Name[strings.LastIndex(n.fn.Function.Name, ".")+1:]
	}
	return ""
}

// runTypedMethods enters, at site, the method name of each type of the program's non-test code
// that implements iface, as a call of the interface's method resolves it
// (program.Program.TypeImplementers), once the gate admits a type whose method it is: a value
// reaches such an interface only by a conversion, as the walk reads a call of the interface's
// method.
func (w *writesWalk) runTypedMethods(site writeSite, iface types.Type, name string) {
	implementers := w.c.prog.TypeImplementers(iface, name)
	for _, fn := range slices.SortedFunc(maps.Keys(implementers), func(x, y *program.Func) int { return strings.Compare(x.Name, y.Name) }) {
		callee := w.c.nodes[fn]
		if callee == nil || !callee.api && fn.Package.Path == apiPath || !w.c.inProduction(callee) {
			continue
		}
		keys := slices.DeleteFunc(slices.Clone(implementers[fn]), func(key string) bool { return !w.c.productionPath(key[:strings.LastIndex(key, ".")]) })
		if !w.gate.admits(keys) {
			w.gate.hold(keys, heldCall{callee: callee, site: site, judging: w.judging})
			continue
		}
		w.edge(callee, site)
	}
}

// typedSigned reports whether the method name of the module's type recv of package path, one no
// summary keeps, has the signature of iface's method of that name, or the pass's packages hold no
// such type, whose signature the census cannot tell then.
func (w *writesWalk) typedSigned(path, recv string, iface types.Type, name string) bool {
	object := w.declaredMethod(path, recv, name)
	return object == nil || ifaceSigned(object, iface, name)
}

// signed reports whether n, a declared method of the program's non-test code named name, has the
// signature of iface's method of that name, or the census cannot tell its signature
// (typedSigned).
func (w *writesWalk) signed(n *node, iface types.Type, name string) bool {
	if n.api {
		return ifaceSigned(n.object, iface, name)
	}
	return w.typedSigned(n.fn.Package.Path, n.fn.Function.Receiver, iface, name)
}

// ifaceSigned reports whether object has the signature of iface's method name, or iface holds no
// such method.
func ifaceSigned(object *types.Func, iface types.Type, name string) bool {
	want, _, _ := types.LookupFieldOrMethod(iface, false, nil, name)
	method, ok := want.(*types.Func)
	return !ok || types.Identical(object.Signature(), method.Signature())
}

// declaredMethod is the method name of the type recv of package path as the pass's packages hold
// it, recv as a summary writes a receiver ("*server", "Service"); nil where they hold none.
func (w *writesWalk) declaredMethod(path, recv, name string) *types.Func {
	pkg := w.c.typesPackage(path)
	if pkg == nil {
		return nil
	}
	recv, _, _ = strings.Cut(strings.TrimPrefix(recv, "*"), "[")
	declared, ok := pkg.Scope().Lookup(recv).(*types.TypeName)
	if !ok {
		return nil
	}
	object, _, _ := types.LookupFieldOrMethod(types.NewPointer(declared.Type()), true, pkg, name)
	fn, _ := object.(*types.Func)
	return fn
}

// listedRefs is each function, or method, name names ("<package>.<function>",
// "<package>.<type>.<method>") that the summary of a package of that name lists as not kept. A
// summary, unlike the pass's export data, holds the methods of an unexported type.
func (c *checker) listedRefs(name string) []program.Ref {
	pkgName, member, ok := strings.Cut(name, ".")
	if !ok {
		return nil
	}
	var refs []program.Ref
	for _, pkg := range c.prog.Packages {
		if ref := (program.Ref{Path: pkg.Path, Name: member}); pkg.Name == pkgName && c.listed(ref) {
			refs = append(refs, ref)
		}
	}
	return refs
}

// listed reports whether the summary of ref's package lists ref as not kept: in Unkept, with
// what it runs outside the module, or in Idle, running nothing.
func (c *checker) listed(ref program.Ref) bool {
	for _, pkg := range c.prog.Packages {
		if pkg.Path != ref.Path {
			continue
		}
		return slices.Contains(pkg.Idle, ref.Name) || slices.ContainsFunc(pkg.Unkept, func(fn program.UnkeptFunc) bool { return fn.Name == ref.Name })
	}
	return false
}

// moduleImplementations is each method, of each named type of a module package the pass imports,
// that the type uses to implement name ("<path>.<interface>"), an interface of another module: the
// methods it declares or takes from an embedded type of the module, never one an embedded
// interface or a type of another module answers, whose implementing value is a type of its own.
func (w *writesWalk) moduleImplementations(name string) []*types.Func {
	path, interfaceName := name[:strings.LastIndex(name, ".")], name[strings.LastIndex(name, ".")+1:]
	packages := map[string]*types.Package{}
	var gather func(pkg *types.Package)
	gather = func(pkg *types.Package) {
		if packages[pkg.Path()] != nil {
			return
		}
		packages[pkg.Path()] = pkg
		for _, imported := range pkg.Imports() {
			gather(imported)
		}
	}
	gather(w.c.pass.Pkg)
	var iface *types.Interface
	if pkg := packages[path]; pkg != nil {
		if declared, ok := pkg.Scope().Lookup(interfaceName).(*types.TypeName); ok {
			iface, _ = declared.Type().Underlying().(*types.Interface)
		}
	}
	if iface == nil {
		return nil
	}
	var methods []*types.Func
	for _, pkgPath := range slices.Sorted(maps.Keys(packages)) {
		pkg := packages[pkgPath]
		if !report.InModule(pkgPath) {
			continue
		}
		for _, typeName := range pkg.Scope().Names() {
			declared, ok := pkg.Scope().Lookup(typeName).(*types.TypeName)
			if !ok || types.IsInterface(declared.Type()) {
				continue
			}
			implementing := declared.Type()
			if !types.Implements(implementing, iface) {
				implementing = types.NewPointer(implementing)
				if !types.Implements(implementing, iface) {
					continue
				}
			}
			for method := range iface.Methods() {
				found, _, _ := types.LookupFieldOrMethod(implementing, true, pkg, method.Name())
				fn, ok := found.(*types.Func)
				if !ok || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) || types.IsInterface(fn.Signature().Recv().Type()) {
					continue
				}
				methods = append(methods, fn)
			}
		}
	}
	return methods
}

// standardLibrary reports whether path, a package's path or a name under it, is the standard
// library's: a path of another module begins with a host, an element with a dot before a slash.
func standardLibrary(path string) bool {
	first, _, nested := strings.Cut(path, "/")
	return !nested || !strings.Contains(first, ".")
}
