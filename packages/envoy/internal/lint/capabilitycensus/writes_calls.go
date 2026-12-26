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

func (w *writesWalk) outboundRead(name string) bool {
	_, read := w.table.OutboundReads[name]
	return read
}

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

func statementReceiver(fn *types.Func) bool {
	recv := fn.Signature().Recv().Type()
	return !report.InModule(fn.Pkg().Path()) || types.IsInterface(recv) || slices.Contains(program.DatabaseReceivers, namedKey(recv))
}

func isStringType(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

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
		case kind == sendsSQL && via != "" && w.paramSent(n, at):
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

func (w *writesWalk) paramSent(n *node, at place) bool {
	entry, named := w.table.ParamSent[n.name]
	if !named {
		return false
	}
	w.paramMet[n.name] = true
	if w.c.code == nil {
		w.c.code = newBuiltCodeWithBoundaries(w.c.prog, w.c.collectionBoundaries)
	}
	hash, missing := w.c.code.codeOf(append([]string{textName(n)}, entry.Functions...))
	switch {
	case len(missing) > 0:
		w.report(n, at, "it calls a func value that sends a statement whose SQL the program summary keeps no text of, and its entry of Census.ParamSent pins the "+
			"code of "+strings.Join(missing, ", ")+", which the census holds no code of", "name each function and declaration as program.TextName does")
	case hash != entry.Code:
		w.report(n, at, "it calls a func value that sends a statement whose SQL the program summary keeps no text of, and Census.ParamSent pins the code "+
			"that builds and sends it as "+entry.Code+", and that code now hashes to "+hash, "read again each function and declaration that builds or sends "+
			"those statements, and pin its hash where the entry's reason holds for it, or take the entry off")
	}
	return true
}

func builtinCall(site *program.CallSite) bool {
	_, builtin := types.Universe.Lookup(site.Call.Expr).(*types.Builtin)
	return builtin
}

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

type outsideCall struct {
	path, recv, name, arg, within       string
	handedTypes, handedInterfaces       []string
	forwarded                           []int
	forwardedTypes, forwardedInterfaces []string
	pointer, iface, value               bool
}

type forwardUse struct {
	n     *node
	where place
	call  outsideCall
}

func (w *writesWalk) handing(n *node, call outsideCall, x *ast.CallExpr, sig *types.Signature) outsideCall {
	var forwarded []int
	if w.mode != valueWalk {
		for at, argument := range x.Args {
			if param := w.paramOf(n, argument); param >= 0 {
				call.forwarded = append(call.forwarded, param)
				forwarded = append(forwarded, at)
			}
		}
	}
	info := w.c.pass.TypesInfo
	call.handedTypes, call.handedInterfaces = program.Handed(info, x, sig, func(argument, _ int) bool { return !slices.Contains(forwarded, argument) })
	if len(forwarded) > 0 {
		call.forwardedTypes, call.forwardedInterfaces = program.Handed(info, x, sig, func(argument, _ int) bool { return slices.Contains(forwarded, argument) })
	}
	return call
}

func (w *writesWalk) forward(n *node, where place, call outsideCall) {
	if len(call.forwarded) == 0 {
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

func (w *writesWalk) passedAt(n *node, site writeSite, params []int) (held, ifaces []string, ok bool) {
	if site.passed || site.expr == nil {
		return nil, nil, false
	}
	info := w.c.pass.TypesInfo
	var sig *types.Signature
	switch {
	case site.shift > 0:
		if value := info.TypeOf(site.expr.Fun); value != nil {
			sig, _ = value.Underlying().(*types.Signature)
		}
		if sig != nil && sig.Params().Len() != len(n.params)+site.shift {
			sig = nil
		}
	case n.object != nil:
		sig = n.object.Signature()
	case n.lit != nil:
		sig, _ = info.TypeOf(n.lit).(*types.Signature)
	}
	if sig == nil {
		return nil, nil, false
	}
	held, ifaces = program.Handed(info, site.expr, sig, func(_, param int) bool { return slices.Contains(params, param-site.shift) })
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
	if w.runHanded(n, where, call) {
		w.forward(n, where, call)
	}
}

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

func pgxRead(call outsideCall) bool {
	return strings.HasPrefix(call.path, pgxModule) && slices.Contains(pgxReads, call.String())
}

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

const (
	statementKey = "a pgx statement"
	argumentsKey = "the encoding of a pgx statement's arguments"
)

func (w *writesWalk) runStatement(n *node, where place, arguments bool) {
	w.runList(n, where, statementKey, statementRuns)
	if arguments {
		w.runList(n, where, argumentsKey, argumentRuns)
	}
}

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

func (w *writesWalk) methodName(n *node) string {
	switch {
	case n.api && n.object != nil && n.object.Signature().Recv() != nil:
		return n.object.Name()
	case !n.api && n.fn != nil && n.fn.Function.Receiver != "" && n.fn.Package.Path != apiPath && w.c.productionPath(n.fn.Package.Path):
		return n.fn.Function.Name[strings.LastIndex(n.fn.Function.Name, ".")+1:]
	}
	return ""
}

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

func (w *writesWalk) typedSigned(path, recv string, iface types.Type, name string) bool {
	object := w.declaredMethod(path, recv, name)
	return object == nil || ifaceSigned(object, iface, name)
}

func (w *writesWalk) signed(n *node, iface types.Type, name string) bool {
	if n.api {
		return ifaceSigned(n.object, iface, name)
	}
	return w.typedSigned(n.fn.Package.Path, n.fn.Function.Receiver, iface, name)
}

func ifaceSigned(object *types.Func, iface types.Type, name string) bool {
	want, _, _ := types.LookupFieldOrMethod(iface, false, nil, name)
	method, ok := want.(*types.Func)
	return !ok || types.Identical(object.Signature(), method.Signature())
}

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

func (c *checker) listed(ref program.Ref) bool {
	for _, pkg := range c.prog.Packages {
		if pkg.Path != ref.Path {
			continue
		}
		return slices.Contains(pkg.Idle, ref.Name) || slices.ContainsFunc(pkg.Unkept, func(fn program.UnkeptFunc) bool { return fn.Name == ref.Name })
	}
	return false
}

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

func standardLibrary(path string) bool {
	first, _, nested := strings.Cut(path, "/")
	return !nested || !strings.Contains(first, ".")
}
