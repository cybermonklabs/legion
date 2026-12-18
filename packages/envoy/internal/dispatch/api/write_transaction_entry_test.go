//go:build !race

package api

import (
	"fmt"
	"go/ast"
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
	var checked []*lockFunction
	for _, fn := range s.functions {
		if fn.path != guardFixtures && (strings.HasPrefix(fn.path, guardDispatch) || fn.path == guardModule+"cmd/dispatch") {
			checked = append(checked, fn)
		}
	}
	s.report(t, s.oneWayIn(checked, reached, rawWriteExceptions))
}

func TestTheOneWayInCheckSeesWhatItGuards(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	reached := s.writeRouteReach([]*lockFunction{s.named["writeguards.RawHandler"], s.named["writeguards.InterfaceHandler"]})
	got := s.oneWayIn(s.fixtureFunctions(), reached, map[guardSite]string{
		{"api/testdata/writeguards", "BackgroundWithNoReason"}: " ",
		{"api/testdata/writeguards", "RawHandler"}:             "A write handler cannot have a raw-pool exception.",
	})
	assertGuardFinds(t, got,
		"writeguards.RawHandler: a write handler reaches a raw transaction",
		"writeguards.writeThroughInterface: a write handler reaches a raw transaction",
		"writeguards.BackgroundWithNoReason: missing reason for raw write",
		"writeguards.SnapshotOptions: use store.Snapshot or store.SnapshotOn")
}

func (s *writeGuardGraph) oneWayIn(checked []*lockFunction, reached map[*lockFunction]bool, reasons map[guardSite]string) []guardDiagnostic {
	var out []guardDiagnostic
	for _, fn := range checked {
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
				if receiver, begin, _ := s.beginCall(call, f); begin && s.mayBeRaw(receiver, nil) && !s.readOnlyOptions(call) {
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
			if op, ok := s.sqlCall(call); ok && op.raw {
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
	return out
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

func (s *writeGuardGraph) mayBeRaw(expr ast.Expr, seen map[*types.Var]bool) bool {
	if expr == nil {
		return false
	}
	t := s.info.TypeOf(expr)
	if t == nil {
		return false
	}
	if isRawPoolType(guardType(t)) {
		return true
	}
	if !types.IsInterface(t) {
		return false
	}
	if v := s.variable(expr); v != nil {
		if seen[v] {
			return false
		}
		if seen == nil {
			seen = map[*types.Var]bool{}
		}
		seen[v] = true
		defer delete(seen, v)
		for _, value := range s.values[v] {
			if s.mayBeRaw(value, seen) {
				return true
			}
		}
		for _, arg := range s.incoming[v] {
			if s.mayBeRaw(arg.value, seen) {
				return true
			}
		}
		return false
	}
	return false
}

func isRawPoolType(typ string) bool {
	return typ != sharedPool && poolStatementReceivers[typ] || typ == guardStore+".RawPool"
}

type guardSQLCall struct {
	method  string
	raw, tx bool
	texts   []ast.Expr
}

func (s *writeGuardGraph) sqlCall(call *ast.CallExpr) (op guardSQLCall, ok bool) {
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
		op.raw = op.raw || isRawPoolType(receiver) || s.mayBeRaw(r, nil)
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

// The store accepts only this textual transaction in a bare batch: an opening BEGIN, a
// closing COMMIT and reads or locks between them (the event horizon's observation).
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
