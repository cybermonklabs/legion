//go:build !race

package api

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Only the separate pools named here are exempt. Reaching any of these sites from a write
// handler invalidates the exemption; a write request must make its write through the type.
var rawWriteExceptions = map[guardSite]string{
	{"docs", "PgVersioned.writeCompaction"}:     "Compaction() folds document history under the room lock in the background, on a pool reserved for compaction.",
	{"docs", "forgetCompactionCandidate"}:       "Compaction() removes a background sweep entry after rechecking it under the room lock.",
	{"docs", "PgVersioned.appendRoomTx"}:        "RoomAppends() pipelines browser updates and the session lock on a connection reserved for room workers.",
	{"duty", "recordPassOn"}:                    "Leases().For reserves the worker's lease connection; this row records the boundary the leased pass has served.",
	{"duty", "TryHold"}:                         "Leases().For isolates background holds; this statement admits one worker while no other worker holds the name.",
	{"duty", "Hold.SetToken"}:                   "Leases().For isolates background holds; only the holder's row can receive its new fence token.",
	{"duty", "Hold.end"}:                        "Leases().For isolates background holds; this releases or lapses the holder's row and wakes the next worker.",
	{"duty", "Hold.renew"}:                      "Leases().For isolates background holds; this extends only the current holder's row.",
	{"events", "Horizon.writePersisted"}:        "Horizon() persists an already proven event cursor after observation waiters have their answer.",
	{"hnswfreeze", "vacuum"}:                    "VACUUM cannot run inside a transaction block; the leased HNSW freeze pass runs it on its own direct connection (store.HNSWFreezeConnections), never inside a request.",
	{"processes", "tryRegister"}:                "The registry's own pool serializes background process admission without taking a request connection.",
	{"processes", "Registration.renew"}:         "The registry's own pool renews its process row independently of request work.",
	{"processes", "Registration.RefreshSchema"}: "The registry's own pool updates the admitted process's schema range.",
	{"processes", "deregister"}:                 "Registration.Deregister passes the registry's own pool, which deletes the process's admission row and both registration rows at shutdown.",
	{"textversions", "filler.batch"}:            "Leases().For reserves a connection budget for the background keyword backfill; its batches are not request writes.",
	{"textversions", "filler.sweep"}:            "The spec vector pass narrows replaced issue versions in batches of its own: in a serving process between the keyword fill's passes, on its leased pool, and from SweepToEnd in tests; never inside a request.",
	{"textversions", "filler.restoreTx"}:        "The keyword-versions-restore command writes narrowed rows whole again in batches of its own, outside any request.",
}

// TestEveryWriteTransactionComesFromTheType checks that request write transactions use
// the classed store type.
func TestEveryWriteTransactionComesFromTheType(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	reached := s.writeRouteReach(writeRouteRoots(t, s))
	checked := s.serverFunctions(t, func(*lockFunction) bool { return true })
	s.report(t, s.oneWayIn(checked, reached, rawWriteExceptions))
}

func TestTheOneWayInCheckSeesWhatItGuards(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	reached := s.writeRouteReach([]*lockFunction{s.named["writeguards.RawHandler"], s.named["writeguards.InterfaceHandler"]})
	got := s.oneWayIn(s.fixtureFunctions(), reached, map[guardSite]string{
		{"api/testdata/writeguards", "BackgroundWithNoReason"}:    " ",
		{"api/testdata/writeguards", "RawHandler"}:                "A write handler cannot have a raw-pool exception.",
		{"api/testdata/writeguards", "ExceptedSourceIntoHelpers"}: "The fixture's reason.",
	})
	assertGuardFinds(t, got,
		"writeguards.RawHandler: a write handler reaches a raw transaction",
		"writeguards.writeThroughInterface: a write handler reaches a raw transaction",
		"writeguards.BackgroundWithNoReason: missing reason for raw write",
		"writeguards.SnapshotOptions: use store.Snapshot or store.SnapshotOn",
		`writeguards.WriteTransactionThroughAnInterface: raw write by SendBatch: "insert into artifacts (id) values ('planted')"`,
		`writeguards.WriteThroughAnInterface: raw write by Exec: "delete from artifacts"`,
		`writeguards.WriteTransactionThroughATypeParameter: raw write by SendBatch: "update artifacts set title = 'planted'"`,
		`writeguards.writeThroughAnAssignedField: raw write by Exec: "delete from artifacts where id = 'field'"`,
		`writeguards.WriteInACallbackThroughAFunctionParameter: raw write by Exec: "delete from artifacts where id = 'callback'"`,
		"writeguards.RawPoolIntoAFunctionValue: raw pgx value pool (*pgxpool.Pool) escapes the trace at internal/dispatch/api/testdata/writeguards/guards.go:")
	for _, d := range got {
		switch d.fn.site {
		case "writeguards.SelfContainedReadThroughAnInterface":
			t.Errorf("a self-contained read sent through an interface was refused: %s", d.why)
		case "writeguards.ExceptedSourceIntoHelpers", "writeguards.writeForAnExceptedSource", "writeguards.writeOnAnExceptedPool":
			t.Errorf("a raw value an exception covers was refused: %s: %s", d.fn.site, d.why)
		case "writeguards.fieldWriter.RawPoolIntoAnUnassignedField":
			t.Errorf("a raw value passed to a function-typed field no code assigns was refused: %s", d.why)
		case "writeguards.WriteOnAParameterNoServerCodePasses":
			t.Errorf("a write on a parameter no code passes a value to was refused: %s", d.why)
		}
	}
}

// oneWayIn refuses each raw write or raw transaction of checked that reasons does not excuse. The
// server's code (linked) is judged by the value trace, which counts no raw value made outside that
// code, nor one made in a function reasons excuses unless a write handler reaches it: an exception
// covers its raw values' whole flow. Other code is judged by assignment alone (guardJudge).
func (s *writeGuardGraph) oneWayIn(checked []*lockFunction, reached map[*lockFunction]bool, reasons map[guardSite]string) []guardDiagnostic {
	served := guardJudge{outside: func(pos token.Pos) bool {
		if !s.linked[s.packageAt(pos)] {
			return true
		}
		fn := s.enclosingAt(pos)
		return fn != nil && strings.TrimSpace(reasons[fn.guardSite()]) != "" && !reached[fn]
	}}
	var out []guardDiagnostic
	for _, fn := range checked {
		judge := guardJudge{assignmentsOnly: true}
		if s.linked[fn.path] {
			judge = served
		}
		deny := func(at ast.Node, why string) { out = append(out, guardDiagnostic{fn, at, why}) }
		raw := func(at ast.Node, why string) {
			if reached[fn] {
				deny(at, "a write handler reaches a "+why)
				return
			}
			reason, listed := reasons[fn.guardSite()]
			if !listed {
				deny(at, why)
				return
			}
			if strings.TrimSpace(reason) == "" {
				deny(at, "missing reason for "+why)
			}
		}
		for _, call := range s.calls[fn] {
			for _, f := range s.symbols(call.Fun) {
				if guardPackage(f) == guardStore && (f.Name() == "InnerConnForTest" || f.Name() == "SetWriteOracleForTest") &&
					fn.path != guardStore+"/storetest" && !(fn.path == guardStore && fn.site == "store.InnerConnForTest" && guardReceiver(f) == guardStore+".classedTx") {
					deny(call, "only storetest and test files may call store."+f.Name())
				}
				if fn.path == guardStore || s.testPackages[fn.path] {
					continue
				}
				if receiver, begin, _ := s.beginCall(call, f); begin && s.mayBeRaw(receiver, judge) && !s.readOnlyOptions(call) {
					raw(call, "raw transaction opened by "+f.FullName())
				}
			}
			if fn.path == guardStore || s.testPackages[fn.path] {
				continue
			}
			for _, arg := range call.Args {
				for _, mode := range s.txOptions(arg, nil) {
					if mode.snapshot {
						deny(call, "use store.Snapshot or store.SnapshotOn instead of RepeatableRead and ReadOnly options")
					}
				}
			}
			if op, ok := s.sqlCallBy(call, judge); ok && op.raw {
				if op.method == "CopyFrom" {
					raw(call, "raw write by CopyFrom")
					continue
				}
				if s.selfContainedRead(op) {
					continue
				}
				for _, sql := range op.texts {
					s.checkSQL(guardCall{fn, call}, sql, nil, func(at guardCall, text string, known bool) {
						if !known || sqlWrites(text) {
							why := "raw write by " + op.method + ": " + displaySQL(text, known)
							if reached[at.fn] && !reached[fn] {
								out = append(out, guardDiagnostic{at.fn, at.expr, "a write handler reaches a " + why})
							} else {
								raw(call, why)
							}
						}
					})
				}
			}
		}
	}
	return append(out, s.rawEscapes(checked, served)...)
}

type guardTxOptions struct{ readOnly, snapshot bool }

func (s *writeGuardGraph) txOptions(expr ast.Expr, seen map[*types.Var]bool) []guardTxOptions {
	if guardType(s.info.TypeOf(expr)) != guardPGX+".TxOptions" {
		return nil
	}
	if lit, ok := ast.Unparen(expr).(*ast.CompositeLit); ok {
		var repeatable, readOnly, customSQL bool
		fields := [...]string{"IsoLevel", "AccessMode", "DeferrableMode", "BeginQuery", "CommitQuery"}
		for i, elt := range lit.Elts {
			field := fields[i]
			if pair, ok := elt.(*ast.KeyValueExpr); ok {
				field, elt = pair.Key.(*ast.Ident).Name, pair.Value
			}
			value, known := s.text(elt)
			switch field {
			case "IsoLevel":
				repeatable = known && value == "repeatable read"
			case "AccessMode":
				readOnly = known && value == "read only"
			case "BeginQuery", "CommitQuery":
				customSQL = customSQL || !known || value != ""
			}
		}
		return []guardTxOptions{{readOnly && !customSQL, readOnly && repeatable}}
	}
	v := s.variable(expr)
	if v == nil || seen[v] {
		return nil
	}
	if seen == nil {
		seen = map[*types.Var]bool{}
	}
	seen[v] = true
	defer delete(seen, v)
	var out []guardTxOptions
	for _, value := range s.values[v] {
		out = append(out, s.txOptions(value, seen)...)
	}
	for _, arg := range s.incoming[v] {
		out = append(out, s.txOptions(arg.value, seen)...)
	}
	return out
}

func (s *writeGuardGraph) readOnlyOptions(call *ast.CallExpr) bool {
	for _, arg := range call.Args {
		modes := s.txOptions(arg, nil)
		if len(modes) != 0 {
			return !slices.ContainsFunc(modes, func(mode guardTxOptions) bool { return !mode.readOnly })
		}
	}
	return false
}

// beginCall distinguishes the driver helper's pool argument from a method receiver.
func (s *writeGuardGraph) beginCall(call *ast.CallExpr, f *types.Func) (receiver ast.Expr, begin, callback bool) {
	if guardPackage(f) == guardPGX && (f.Name() == "BeginFunc" || f.Name() == "BeginTxFunc") && len(call.Args) >= 2 {
		return call.Args[1], true, true
	}
	if f.Signature().Recv() == nil || (f.Name() != "Begin" && f.Name() != "BeginTx") {
		return nil, false, false
	}
	if s.argumentOffset(call) == 1 {
		return call.Args[0], true, false
	}
	s.functionValues(call.Fun, func(e ast.Expr, obj *types.Func) {
		if f == obj {
			receiver = s.receiver(e)
		}
	})
	return receiver, true, false
}

// guardJudge is how rawOrigin judges the raw pgx values it finds. outside reports a place whose raw
// values it does not count, as an exception covers them; nil for none. assignmentsOnly limits the
// trace to the values assigned or passed to a variable, so an interface holds a raw value only
// where a value of a raw type reaches it so, and a call makes one only by its result's type.
type guardJudge struct {
	outside         func(token.Pos) bool
	assignmentsOnly bool
}

// guardTrace is one search of rawOrigin under its judge: each variable, call result and method
// walk it has read, with whether only raw values the judge does not count reach it.
type guardTrace struct {
	guardJudge
	seen map[any]bool
}

func (j guardJudge) trace() *guardTrace { return &guardTrace{j, map[any]bool{}} }

// made is the origin of a raw value made at n: n, or, where the judge does not count what is made
// there, none and covered.
func (t *guardTrace) made(n ast.Node) (origin ast.Node, covered bool) {
	if t.outside != nil && t.outside(n.Pos()) {
		return nil, true
	}
	return n, false
}

// madeFrom is the origin of a raw value made at n from the one the trace found as from and
// covered, as a begin makes a transaction of a pool: made(n) where it counts that one, else what
// it found of it.
func (t *guardTrace) madeFrom(n, from ast.Node, covered bool) (ast.Node, bool) {
	if from == nil {
		return nil, covered
	}
	return t.made(n)
}

// guardFlow gathers what a trace finds reaching one place: the origin it counts, and whether it
// found raw values it does not count.
type guardFlow struct {
	origin  ast.Node
	covered bool
}

// add takes one finding and reports whether it is an origin, which ends the search.
func (f *guardFlow) add(origin ast.Node, covered bool) bool {
	f.origin, f.covered = origin, f.covered || covered
	return origin != nil
}

// mayBeRaw reports whether expr may hold a raw pgx value judge counts: a pool or connection
// outside the classed store type, or a transaction one of those began.
func (s *writeGuardGraph) mayBeRaw(expr ast.Expr, judge guardJudge) bool {
	origin, _ := s.rawOrigin(expr, judge.trace())
	return origin != nil
}

func isRawPoolType(typ string) bool {
	return typ != sharedPool && poolStatementReceivers[typ] || typ == guardStore+".RawPool"
}

// rawOrigin is where the trace finds the raw pgx value expr holds made, or, for a value of a raw
// type it finds no maker of, where that value is first held; nil where it finds no raw value the
// judge counts, covered where it finds only raw values the judge does not count. An interface or a
// type parameter holds a raw value only where the trace finds one reaching it: a value assigned to
// it, an argument passed for it by a call that runs its function (passesTo), the result of a call
// it was assigned from, or the transaction of a begin on a raw value. A parameter whose every
// argument the trace sees (judgedAtCallers) makes no value: the trace judges the one each caller
// passes, so such a parameter only tests pass a value to holds none in the server. Any other
// parameter of a raw type, and every one by assignment alone (guardJudge), is where its value is
// first held, as any other variable is.
func (s *writeGuardGraph) rawOrigin(expr ast.Expr, t *guardTrace) (origin ast.Node, covered bool) {
	if expr == nil {
		return nil, false
	}
	expr = ast.Unparen(expr)
	typ := s.info.TypeOf(expr)
	if typ == nil {
		return nil, false
	}
	raw := isRawPoolType(guardType(typ))
	if !raw && !types.IsInterface(typ) {
		return nil, false
	}
	if call, ok := expr.(*ast.CallExpr); ok {
		return s.rawResult(call, 0, t)
	}
	var flow guardFlow
	v := s.variable(expr)
	if covered, seen := t.seen[v]; v != nil && seen {
		flow.covered = covered
	} else if v != nil {
		t.seen[v] = false
		for _, value := range s.values[v] {
			if flow.add(s.rawOrigin(value, t)) {
				return flow.origin, false
			}
		}
		if !t.assignmentsOnly {
			for _, result := range s.results[v] {
				if flow.add(s.rawResult(result.call, result.index, t)) {
					return flow.origin, false
				}
			}
		}
		for _, arg := range s.incoming[v] {
			if !t.assignmentsOnly && !s.passesTo(arg.expr, v) {
				continue
			}
			if flow.add(s.rawOrigin(arg.value, t)) {
				return flow.origin, false
			}
		}
		if !t.assignmentsOnly {
			for _, begin := range s.begunOn[v] {
				from, covered := s.rawOrigin(begin.receiver, t)
				if flow.add(t.madeFrom(begin.call, from, covered)) {
					return flow.origin, false
				}
			}
		}
		t.seen[v] = flow.covered
	}
	switch {
	case !raw || flow.covered:
		return nil, flow.covered
	case v != nil && s.judgedAtCallers[v] && !t.assignmentsOnly:
		return nil, false
	case v != nil && !v.IsField():
		return t.made(guardPos(v.Pos()))
	}
	return t.made(expr)
}

// rawResult is rawOrigin of result index of call: the call itself where that result's type is raw
// (none where it is a method of a receiver whose raw values the judge does not count), where it is
// the transaction of a begin on a raw value, or where the call is a method of an interface or type
// parameter whose receiver holds a value with a method of that name that returns a raw type there
// (as *pgxpool.Pool's Acquire does); else what the bodies the call runs return.
func (s *writeGuardGraph) rawResult(call *ast.CallExpr, index int, t *guardTrace) (origin ast.Node, covered bool) {
	key := guardResult{call, index}
	if covered, seen := t.seen[key]; seen {
		return nil, covered
	}
	t.seen[key] = false
	defer func() { t.seen[key] = covered }()
	if isRawPoolType(guardType(guardResultType(s.info.TypeOf(call), index))) {
		if t.outside != nil {
			r := s.receiver(call.Fun)
			if s.argumentOffset(call) == 1 {
				r = call.Args[0]
			}
			if from, covered := s.rawOrigin(r, t); from == nil && covered {
				return nil, true
			}
		}
		return t.made(call)
	}
	if t.assignmentsOnly {
		return nil, false
	}
	var flow guardFlow
	for _, f := range s.symbols(call.Fun) {
		if receiver, begin, callback := s.beginCall(call, f); begin && !callback && index == 0 {
			from, covered := s.rawOrigin(receiver, t)
			if flow.add(t.madeFrom(call, from, covered)) {
				return flow.origin, false
			}
		}
		if r := s.receiver(call.Fun); f.Signature().Recv() != nil && r != nil && types.IsInterface(s.info.TypeOf(r)) {
			if made, covered := s.methodMakesRaw(r, f, index, t); !made {
				flow.add(nil, covered)
			} else if flow.add(t.made(call)) {
				return flow.origin, false
			}
		}
	}
	for _, body := range s.direct(call) {
		if classedAdapter(body) {
			continue
		}
		for _, ret := range s.allReturns[body] {
			if len(ret.Results) == 1 {
				if inner, ok := ast.Unparen(ret.Results[0]).(*ast.CallExpr); ok {
					if _, tuple := s.info.TypeOf(inner).(*types.Tuple); tuple {
						if flow.add(s.rawResult(inner, index, t)) {
							return flow.origin, false
						}
						continue
					}
				}
			}
			if index < len(ret.Results) && flow.add(s.rawOrigin(ret.Results[index], t)) {
				return flow.origin, false
			}
		}
	}
	return nil, flow.covered
}

// guardMethodWalk marks a receiver variable methodMakesRaw has read for one method's result.
type guardMethodWalk struct {
	v     *types.Var
	name  string
	index int
}

// methodMakesRaw reports whether a value the trace finds for receiver r has a method of f's name
// whose result index has a raw type, and whether it finds such values only where its judge does not
// count them.
func (s *writeGuardGraph) methodMakesRaw(r ast.Expr, f *types.Func, index int, t *guardTrace) (made, covered bool) {
	r = ast.Unparen(r)
	typ := s.info.TypeOf(r)
	if typ == nil {
		return false, false
	}
	if !types.IsInterface(typ) {
		method, _, _ := types.LookupFieldOrMethod(typ, true, f.Pkg(), f.Name())
		m, ok := method.(*types.Func)
		if !ok || !isRawPoolType(guardType(guardResultType(m.Signature().Results(), index))) {
			return false, false
		}
		var origin ast.Node
		if isRawPoolType(guardType(typ)) {
			origin, covered = s.rawOrigin(r, t)
		} else {
			origin, covered = t.made(r)
		}
		return origin != nil, covered
	}
	v := s.variable(r)
	key := guardMethodWalk{v, f.Name(), index}
	if v == nil {
		return false, false
	}
	if covered, seen := t.seen[key]; seen {
		return false, covered
	}
	t.seen[key] = false
	defer func() { t.seen[key] = covered }()
	for _, value := range s.values[v] {
		made, c := s.methodMakesRaw(value, f, index, t)
		if made {
			return true, false
		}
		covered = covered || c
	}
	for _, arg := range s.incoming[v] {
		made, c := s.methodMakesRaw(arg.value, f, index, t)
		if made {
			return true, false
		}
		covered = covered || c
	}
	return false, covered
}

func guardResultType(t types.Type, index int) types.Type {
	if tuple, ok := t.(*types.Tuple); ok {
		if index < tuple.Len() {
			return tuple.At(index).Type()
		}
		return nil
	}
	if index == 0 {
		return t
	}
	return nil
}

// classedAdapter reports whether fn is a method of the store's classed types, whose results are
// classed whatever their bodies hold.
func classedAdapter(fn *lockFunction) bool {
	if fn.sig == nil || fn.sig.Recv() == nil {
		return false
	}
	switch guardType(fn.sig.Recv().Type()) {
	case sharedPool, guardStore + ".classedTx", guardStore + ".savepoint":
		return true
	}
	return false
}

// guardPos is a position as a node, for a diagnostic at a variable's declaration.
type guardPos token.Pos

func (p guardPos) Pos() token.Pos { return token.Pos(p) }
func (p guardPos) End() token.Pos { return token.Pos(p) }

// rawEscapes reports each raw pgx value judge counts in checked's server code (linked) outside the
// store that leaves the trace (rawOrigin) into a place whose type is not raw: passed to a call whose
// body the trace does not follow, or stored into a map, slice or channel, a positional struct
// field, through a pointer, or converted. It reports each where the trace finds the value made.
func (s *writeGuardGraph) rawEscapes(checked []*lockFunction, judge guardJudge) []guardDiagnostic {
	holders := s.rawTypes()
	canHold := func(t types.Type) bool {
		iface, ok := t.Underlying().(*types.Interface)
		return ok && slices.ContainsFunc(holders, func(raw types.Type) bool { return types.Implements(raw, iface) })
	}
	origins := map[*types.Var]ast.Node{}
	originOf := func(e ast.Expr) ast.Node {
		v := s.variable(e)
		if origin, ok := origins[v]; ok && v != nil {
			return origin
		}
		origin, _ := s.rawOrigin(e, judge.trace())
		if v != nil {
			origins[v] = origin
		}
		return origin
	}
	qualifier := func(p *types.Package) string { return p.Name() }
	var out []guardDiagnostic
	for _, fn := range checked {
		if !s.linked[fn.path] || strings.HasPrefix(fn.path, guardStore) || s.testPackages[fn.path] {
			continue
		}
		var stack []ast.Node
		ast.Inspect(fn.body, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if _, literal := n.(*ast.FuncLit); literal {
				return false
			}
			parents := stack
			stack = append(stack, n)
			e, ok := n.(ast.Expr)
			if !ok || len(parents) == 0 || !s.rawCandidate(e, parents[len(parents)-1]) {
				return true
			}
			t := s.info.TypeOf(e)
			if !isRawPoolType(guardType(t)) && !(types.IsInterface(t) && canHold(t)) {
				return true
			}
			how, at := s.rawEscape(parents, e)
			if how == "" {
				return true
			}
			origin := originOf(e)
			if origin == nil {
				return true
			}
			source := s.enclosingAt(origin.Pos())
			if source == nil {
				source = fn
			}
			out = append(out, guardDiagnostic{source, origin, fmt.Sprintf("raw pgx value %s (%s) escapes the trace at %s: %s",
				types.ExprString(e), types.TypeString(t, qualifier), s.line(fn.source, at), how)})
			return true
		})
	}
	return out
}

// rawTypes are the raw pgx values' types, which an interface can hold a raw value through.
func (s *writeGuardGraph) rawTypes() []types.Type {
	var out []types.Type
	found := map[string]bool{}
	for _, obj := range s.info.Uses {
		name, ok := obj.(*types.TypeName)
		if !ok || name.Pkg() == nil {
			continue
		}
		path := name.Pkg().Path() + "." + name.Name()
		if found[path] {
			continue
		}
		switch {
		case path == guardPGX+".Tx":
			out = append(out, name.Type())
		case isRawPoolType(path):
			out = append(out, types.NewPointer(name.Type()))
		default:
			continue
		}
		found[path] = true
	}
	return out
}

// rawCandidate reports whether e, under parent, is a value rawEscapes follows: a variable or field
// read, or a call with one result.
func (s *writeGuardGraph) rawCandidate(e ast.Expr, parent ast.Node) bool {
	switch e := e.(type) {
	case *ast.Ident:
		if sel, ok := parent.(*ast.SelectorExpr); ok && sel.Sel == e {
			return false
		}
		_, variable := s.info.Uses[e].(*types.Var)
		return variable
	case *ast.SelectorExpr:
		_, variable := s.object(e).(*types.Var)
		return variable
	case *ast.CallExpr:
		_, tuple := s.info.TypeOf(e).(*types.Tuple)
		return !tuple && !s.info.Types[e.Fun].IsType()
	}
	return false
}

// rawEscape says how the value e, under parents, leaves the trace, and where; "" where it does
// not: a read of its method or field, an assignment the trace follows (bind), an argument it
// follows (incoming) or whose parameter has a raw type, a return (rawResult), a comparison.
func (s *writeGuardGraph) rawEscape(parents []ast.Node, e ast.Expr) (string, ast.Node) {
	child := ast.Node(e)
	i := len(parents) - 1
	for ; i >= 0; i-- {
		if _, paren := parents[i].(*ast.ParenExpr); !paren {
			break
		}
		child = parents[i]
	}
	if i < 0 {
		return "", nil
	}
	raw := func(t types.Type) bool { return isRawPoolType(guardType(t)) }
	switch p := parents[i].(type) {
	case *ast.CallExpr:
		for index, arg := range p.Args {
			if arg == child {
				return s.rawArgumentEscape(p, index)
			}
		}
	case *ast.AssignStmt:
		for index, rhs := range p.Rhs {
			if rhs != child || len(p.Lhs) != len(p.Rhs) {
				continue
			}
			switch lhs := ast.Unparen(p.Lhs[index]).(type) {
			case *ast.IndexExpr:
				if !raw(s.info.TypeOf(lhs)) {
					return "stored into a map or slice element", lhs
				}
			case *ast.StarExpr:
				if !raw(s.info.TypeOf(lhs)) {
					return "stored through a pointer", lhs
				}
			}
		}
	case *ast.KeyValueExpr:
		if p.Value == child && i > 0 {
			if lit, ok := parents[i-1].(*ast.CompositeLit); ok {
				if m, ok := s.info.TypeOf(lit).Underlying().(*types.Map); ok && !raw(m.Elem()) {
					return "stored into a map literal", p
				}
			}
		}
	case *ast.CompositeLit:
		literal := s.info.TypeOf(p).Underlying()
		if pointer, ok := literal.(*types.Pointer); ok {
			literal = pointer.Elem().Underlying()
		}
		for index, element := range p.Elts {
			if element != child {
				continue
			}
			switch u := literal.(type) {
			case *types.Struct:
				if index < u.NumFields() && !raw(u.Field(index).Type()) {
					return "stored into a positional struct field", p
				}
			case *types.Slice:
				if !raw(u.Elem()) {
					return "stored into a slice literal", p
				}
			case *types.Array:
				if !raw(u.Elem()) {
					return "stored into an array literal", p
				}
			}
		}
	case *ast.SendStmt:
		if ch, ok := s.info.TypeOf(p.Chan).Underlying().(*types.Chan); ok && p.Value == child && !raw(ch.Elem()) {
			return "sent on a channel", p
		}
	case *ast.UnaryExpr:
		if p.Op == token.AND {
			return "its address taken", p
		}
	}
	return "", nil
}

// rawArgumentEscape says how a raw value passed as argument index of call leaves the trace.
func (s *writeGuardGraph) rawArgumentEscape(call *ast.CallExpr, index int) (string, ast.Node) {
	raw := func(t types.Type) bool { return isRawPoolType(guardType(t)) }
	if conversion := s.info.Types[call.Fun]; conversion.IsType() {
		if raw(conversion.Type) {
			return "", nil
		}
		return "converted to " + types.ExprString(call.Fun), call
	}
	if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok {
		if builtin, ok := s.info.Uses[id].(*types.Builtin); ok {
			if slice, ok := s.info.TypeOf(call).Underlying().(*types.Slice); ok && builtin.Name() == "append" && index > 0 && !raw(slice.Elem()) {
				return "appended to a slice", call
			}
			return "", nil
		}
	}
	offset := s.argumentOffset(call)
	if index < offset {
		return "", nil
	}
	for _, f := range s.symbols(call.Fun) {
		if receiver, begin, _ := s.beginCall(call, f); begin && receiver == call.Args[index] {
			return "", nil
		}
	}
	if sig, ok := s.info.TypeOf(call.Fun).Underlying().(*types.Signature); ok {
		params := sig.Params()
		var param types.Type
		switch {
		case sig.Variadic() && index >= params.Len()-1 && !call.Ellipsis.IsValid():
			if slice, ok := params.At(params.Len() - 1).Type().(*types.Slice); ok {
				param = slice.Elem()
			}
		case index < params.Len():
			param = params.At(index).Type()
		}
		// A body of the module that takes a raw type is judged itself: at each caller's source where
		// the trace sees every argument (judgedAtCallers), else with the parameter as a source. A
		// library's is built for a raw value.
		if raw(param) {
			return "", nil
		}
	}
	bodies, unread := s.heldBodies(call.Fun)
	if !unread && !slices.ContainsFunc(bodies, func(body *lockFunction) bool {
		return body.sig == nil || index-offset >= body.sig.Params().Len() || body.sig.Variadic() && index-offset >= body.sig.Params().Len()-1
	}) {
		return "", nil
	}
	if f := s.called(call.Fun); f != nil {
		return "passed to " + f.FullName() + ", whose body the trace does not follow", call
	}
	return "passed to " + types.ExprString(call.Fun) + ", a function value the trace does not follow", call
}

// heldBodies are the bodies a call of fun runs in the server's program, and whether fun may hold a
// function the trace cannot read. A function-typed field holds what the server's code (linked)
// assigns it, so one the server never assigns holds nothing, and a value passed to it reaches no
// code. Another variable holds what is assigned to it, and one assigned nothing, as a parameter,
// holds a function the trace cannot read.
func (s *writeGuardGraph) heldBodies(fun ast.Expr) (bodies []*lockFunction, unread bool) {
	seen := map[*types.Var]bool{}
	var hold func(ast.Expr)
	hold = func(e ast.Expr) {
		v := s.variable(e)
		if v == nil {
			found := s.bodies(e)
			bodies = append(bodies, found...)
			unread = unread || len(found) == 0
			return
		}
		if seen[v] {
			return
		}
		seen[v] = true
		values := s.values[v]
		unread = unread || !v.IsField() && len(values) == 0
		for _, value := range values {
			if !v.IsField() || s.linked[s.packageAt(value.Pos())] {
				hold(value)
			}
		}
	}
	hold(fun)
	return bodies, unread
}

// passesTo reports whether call passes its arguments to param's function in the server's program:
// a call through a function value does only where that value holds the function (heldBodies).
func (s *writeGuardGraph) passesTo(call *ast.CallExpr, param *types.Var) bool {
	if s.variable(call.Fun) == nil {
		return true
	}
	bodies, _ := s.heldBodies(call.Fun)
	return slices.ContainsFunc(bodies, func(body *lockFunction) bool {
		return body.sig != nil && slices.Contains(slices.Collect(body.sig.Params().Variables()), param)
	})
}

type guardSQLCall struct {
	method  string
	raw, tx bool
	texts   []ast.Expr
}

// sqlCall is sqlCallBy as the rework check judges a statement: with no exception, and in the store,
// whose types hold raw values by design and which the one-way-in check leaves to them, by
// assignment alone.
func (s *writeGuardGraph) sqlCall(call *ast.CallExpr) (guardSQLCall, bool) {
	fn := s.enclosingAt(call.Pos())
	return s.sqlCallBy(call, guardJudge{assignmentsOnly: fn != nil && fn.path == guardStore})
}

// sqlCallBy is the statement call sends, if any, with whether judge counts a raw value it may be
// sent on: one the trace finds reaching its receiver, where the receiver is a raw value or an
// interface, and otherwise a receiver whose method is a raw type's, as a struct that embeds a pool.
func (s *writeGuardGraph) sqlCallBy(call *ast.CallExpr, judge guardJudge) (op guardSQLCall, ok bool) {
	for _, f := range s.symbols(call.Fun) {
		switch f.Name() {
		case "Exec", "Query", "QueryRow", "CopyFrom", "SendBatch":
		default:
			continue
		}
		if f.Signature().Recv() == nil {
			continue
		}
		op.method = f.Name()
		receiver := guardReceiver(f)
		op.tx = op.tx || receiver == guardPGX+".Tx" || receiver == guardStore+".classedTx"
		r := s.receiver(call.Fun)
		if s.argumentOffset(call) == 1 {
			r = call.Args[0]
		}
		if r == nil {
			s.functionValues(call.Fun, func(e ast.Expr, obj *types.Func) {
				if f == obj {
					r = s.receiver(e)
				}
			})
		}
		origin, _ := s.rawOrigin(r, judge.trace())
		var traced bool
		if typ := s.info.TypeOf(r); r != nil && typ != nil {
			traced = isRawPoolType(guardType(typ)) || types.IsInterface(typ)
		}
		op.raw = op.raw || origin != nil || isRawPoolType(receiver) && !traced
		if !op.raw && !op.tx && receiver != sharedPool {
			continue
		}
		ok = true
	}
	if !ok || op.method == "CopyFrom" {
		return
	}
	args := call.Args[s.argumentOffset(call):]
	if len(args) < 2 {
		return
	}
	if op.method == "SendBatch" {
		for _, queue := range s.batchQueries(args[1], map[*types.Var]bool{}) {
			if len(queue.Args) > 0 {
				op.texts = append(op.texts, queue.Args[0])
			}
		}
		if len(op.texts) == 0 {
			op.texts = append(op.texts, nil)
		}
	} else {
		op.texts = append(op.texts, args[1])
	}
	return
}

// A raw batch may bound its own transaction only as this text: an opening BEGIN, a closing COMMIT
// and reads or locks between them. The event horizon's observation and mark send such a batch on
// the connection HorizonDB.Acquire returns.
func (s *writeGuardGraph) selfContainedRead(op guardSQLCall) bool {
	if op.method != "SendBatch" || len(op.texts) < 2 {
		return false
	}
	for i, sql := range op.texts {
		text, known := s.text(sql)
		if !known {
			return false
		}
		switch i {
		case 0:
			if !strings.EqualFold(strings.TrimSpace(text), "begin") {
				return false
			}
		case len(op.texts) - 1:
			if !strings.EqualFold(strings.TrimSpace(text), "commit") {
				return false
			}
		default:
			if class := store.ClassOf(text); class != store.Read && class != store.Lock {
				return false
			}
		}
	}
	return true
}

func (s *writeGuardGraph) checkSQL(site guardCall, expr ast.Expr, seen map[*types.Var]bool, visit func(guardCall, string, bool)) {
	if text, ok := s.text(expr); ok {
		visit(site, text, true)
		return
	}
	if v := s.variable(expr); v != nil && (len(s.values[v]) > 0 || len(s.incoming[v]) > 0) {
		if seen[v] {
			return
		}
		if seen == nil {
			seen = map[*types.Var]bool{}
		}
		seen[v] = true
		defer delete(seen, v)
		for _, value := range s.values[v] {
			s.checkSQL(site, value, seen, visit)
		}
		for _, arg := range s.incoming[v] {
			s.checkSQL(arg.guardCall, arg.value, seen, visit)
		}
		return
	}
	if text, ok := literalText(expr, site.fn.pkg, s.constants); ok {
		visit(site, text, true)
		return
	}
	visit(site, "", false)
}

func sqlWrites(text string) bool {
	switch store.ClassOf(text) {
	case store.Write, store.Copy, store.Bookkeeping:
		return true
	}
	return false
}

func displaySQL(text string, known bool) string {
	if !known {
		return "SQL whose class cannot be determined"
	}
	return fmt.Sprintf("%q", strings.Join(strings.Fields(text), " "))
}

func (s *writeGuardGraph) writeRouteReach(roots []*lockFunction) map[*lockFunction]bool {
	return s.walk(roots, func(_ *lockFunction, call *ast.CallExpr) []*lockFunction { return s.callees(call) })
}

// guardIsAssign reports which object receives the first result of call.
func (s *writeGuardGraph) guardIsAssign(n ast.Node, call *ast.CallExpr) *types.Var {
	switch a := n.(type) {
	case *ast.AssignStmt:
		for i, value := range a.Rhs {
			if value == call && i < len(a.Lhs) {
				return s.variable(a.Lhs[i])
			}
		}
	case *ast.ValueSpec:
		for i, value := range a.Values {
			if value == call && i < len(a.Names) {
				return s.variable(a.Names[i])
			}
		}
	}
	return nil
}
