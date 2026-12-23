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

// Each function named here may write on a raw pgx value, a pool or connection beside the store's
// classed type, and each raw value it makes is excepted wherever it flows. A write request makes
// its write through the type: a write handler that reaches a function named here voids its
// exception, and a statement a write handler reaches is refused on any raw value, excepted or not.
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
	reached := s.writeRouteReach([]*lockFunction{
		s.named["writeguards.RawHandler"], s.named["writeguards.InterfaceHandler"], s.named["writeguards.compactionWorker.Handle"],
	})
	got := s.oneWayIn(s.fixtureFunctions(), reached, map[guardSite]string{
		{"api/testdata/writeguards", "BackgroundWithNoReason"}:    " ",
		{"api/testdata/writeguards", "RawHandler"}:                "A write handler cannot have a raw-pool exception.",
		{"api/testdata/writeguards", "ExceptedSourceIntoHelpers"}: "The fixture's reason.",
		{"api/testdata/writeguards", "compactionWorker.Start"}:    "The fixture's reason.",
		{"api/testdata/writeguards", "acquireOrPool"}:             "The fixture's reason.",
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
		"writeguards.RawPoolIntoAFunctionValue: raw pgx value pool (*pgxpool.Pool) escapes the trace at internal/dispatch/api/testdata/writeguards/guards.go:",
		`writeguards.compactionWorker.Handle: a write handler reaches a raw write by Exec: "delete from artifacts where id = 'handled'"`,
		"writeguards.compactionWorker.Start: raw pgx value w.pool (*pgxpool.Pool) escapes the trace at internal/dispatch/api/testdata/writeguards/guards.go:",
		`writeguards.writeOnAPoolPassedOrTaken: raw write by Exec: "delete from artifacts where id = 'taken'"`,
		`writeguards.interfaceWriter.WritePool: raw write by Exec: "delete from artifacts where id = 'interface'"`,
		`writeguards.parameterSweeper.SweepPool: raw write by Exec: "delete from artifacts where id = 'type parameter'"`,
		`writeguards.writeThroughAPositionalField: raw write by Exec: "delete from artifacts where id = 'positional'"`,
		"writeguards.tupleWriter.RawPoolIntoAFieldFromATuple: raw pgx value pool (*pgxpool.Pool) escapes the trace at internal/dispatch/api/testdata/writeguards/guards.go:",
		`writeguards.WriteOnAPoolAnExceptedHelperReturns: raw write by Exec: "delete from artifacts where id = 'returned'"`,
		`writeguards.writeOnAPassedPool: raw write by Exec: "delete from artifacts where id = 'passed'"`,
		"writeguards.beginOnATupleArgument: raw transaction opened by (*github.com/jackc/pgx/v5/pgxpool.Pool).Begin")
	for _, d := range got {
		switch d.fn.site {
		case "writeguards.SelfContainedReadThroughAnInterface":
			t.Errorf("a self-contained read sent through an interface was refused: %s", d.why)
		case "writeguards.ExceptedSourceIntoHelpers", "writeguards.writeForAnExceptedSource", "writeguards.writeInATransactionOnAnExceptedPool",
			"writeguards.writeOnAnExceptedPool", "writeguards.acquireOrPool":
			t.Errorf("a raw value an exception covers was refused: %s: %s", d.fn.site, d.why)
		case "writeguards.fieldWriter.RawPoolIntoAnUnassignedField":
			t.Errorf("a raw value passed to a function-typed field no code assigns was refused: %s", d.why)
		case "writeguards.WriteOnAParameterNoServerCodePasses":
			t.Errorf("a write on a parameter no code passes a value to was refused: %s", d.why)
		}
	}

	// The trace leaves out the store package alone (exemptStore): it reads the tuple results and
	// callback transactions of the store's sub-packages the server links as of other server code.
	var tuples, callbacks int
	var unread []string
	for _, source := range s.sources {
		if !strings.HasPrefix(source.importPath, guardStore+"/") || !s.linked[source.importPath] {
			continue
		}
		ast.Inspect(source.file, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok || len(assign.Lhs) < 2 || len(assign.Rhs) != 1 {
				return true
			}
			call, ok := ast.Unparen(assign.Rhs[0]).(*ast.CallExpr)
			if v := s.variable(assign.Lhs[0]); ok && v != nil {
				tuples++
				if !slices.Contains(s.results[v], guardResult{call, 0}) {
					unread = append(unread, s.line(source, assign)+": a tuple result")
				}
			}
			return true
		})
	}
	for _, fn := range s.functions {
		if !strings.HasPrefix(fn.path, guardStore+"/") || !s.linked[fn.path] {
			continue
		}
		for _, call := range s.calls[fn] {
			for _, f := range s.symbols(call.Fun) {
				if _, _, callback := s.beginCall(call, f); !callback {
					continue
				}
				for _, body := range s.bodies(call.Args[len(call.Args)-1]) {
					callbacks++
					if body.sig == nil || body.sig.Params().Len() == 0 ||
						!slices.ContainsFunc(s.begunOn[body.sig.Params().At(0)], func(begin guardBegin) bool { return begin.call == call }) {
						unread = append(unread, s.line(fn.source, call)+": a callback transaction")
					}
				}
			}
		}
	}
	if tuples == 0 || callbacks == 0 {
		t.Errorf("the self-check finds %d tuple assignments and %d callback begins in the store's linked sub-packages; it needs one of each", tuples, callbacks)
	}
	for _, missed := range unread {
		t.Errorf("the trace does not read %s in a sub-package of the store", missed)
	}
}

// oneWayIn refuses each raw write or raw transaction of checked that reasons does not excuse. The
// server's code (linked) is judged by the value trace. In a function a write handler reaches, the
// trace counts every raw value made in that code (handled); elsewhere it counts none made in a
// function reasons excuses that no write handler reaches, as an exception covers its raw values'
// whole flow (served). Other code is judged by assignment alone (guardJudge).
//
// It does not see:
//   - a raw value another module passes through an interface no module code names (pgx's BatchTracer, ConnectTracer);
//   - a raw value behind a method promoted from an embedded interface field (wrapper{execer: pool}.Exec);
//   - a Begin promoted from an embedded pool (struct{ *pgxpool.Pool });
//   - a raw value asserted to an interface (q.(execer), a comma-ok assertion, a type switch's variable);
//   - a raw value taken as a method value (pool.Exec passed to a function);
//   - a raw value returned as an interface by a function literal or a function taken as a value;
//   - a raw value in a keyed slice or array literal ([]beginner{0: pool});
//   - a raw value passed to linked code outside internal/dispatch and cmd/dispatch (internal/pgmigrate), which no check reads;
//   - a raw value passed to a library function or stored in another module's struct (stdlib.OpenDBFromPool(pool));
//   - SQL sent through the PgConn() of a raw connection;
//   - a write a helper queues into a batch its caller ends with COMMIT, which then passes as a self-contained read.
func (s *writeGuardGraph) oneWayIn(checked []*lockFunction, reached map[*lockFunction]bool, reasons map[guardSite]string) []guardDiagnostic {
	unlinked := func(pos token.Pos) bool { return !s.linked[s.packageAt(pos)] }
	handled := guardJudge{outside: unlinked}
	served := guardJudge{outside: func(pos token.Pos) bool {
		if unlinked(pos) {
			return true
		}
		fn := s.enclosingAt(pos)
		return fn != nil && strings.TrimSpace(reasons[fn.guardSite()]) != "" && !reached[fn]
	}}
	var out []guardDiagnostic
	for _, fn := range checked {
		judge := guardJudge{assignmentsOnly: true}
		switch {
		case s.linked[fn.path] && reached[fn]:
			judge = handled
		case s.linked[fn.path]:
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
				if exemptStore(fn.path) || s.testPackages[fn.path] {
					continue
				}
				if receiver, begin, _ := s.beginCall(call, f); begin && !s.readOnlyOptions(call) {
					if origin, _ := s.rawOrigin(receiver, judge.trace()); origin != nil {
						raw(call, "raw transaction opened by "+f.FullName())
					}
				}
			}
			if exemptStore(fn.path) || s.testPackages[fn.path] {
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
	return append(out, s.rawEscapes(checked, reached, served, handled)...)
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

type guardSQLCall struct {
	method  string
	raw, tx bool
	texts   []ast.Expr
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
		r := s.callReceiver(call)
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
			traced = rawType(typ) || types.IsInterface(typ)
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
