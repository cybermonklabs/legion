//go:build !race

package api

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
)

const expiryClaimProofPath = "internal/dispatch/outbox/role_expiry.go"
const expiryClaimProofTable = "outbox_role_copy_expiries"

// The complete tree matters: a second CTE, expression or statement can wait after candidate locks.
const expiryClaimSQLContract = `
with claimed as (
	update outbox_role_copy_expiries set next_attempt_at = now() + $2
	where (event_id, role, keep_attempt) in (
		select pending.event_id, pending.role, pending.keep_attempt from outbox_role_copy_expiries pending
		where pending.settled_at is null and (pending.next_attempt_at is null or pending.next_attempt_at <= now())
		  and exists (select 1 from duty_holds where name = $3 and holder = $4 and expires_at > now())
		  and not exists (
			select 1 from outbox_role_copy_expiries ended
			where ended.event_id = pending.event_id and ended.role = pending.role and ended.outcome = $5
		  )
		order by pending.received_at
		limit $1
		for update of pending skip locked
	)
	returning event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, attempt_count, next_attempt_at
)
select event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, attempt_count, next_attempt_at
from claimed`

const expiryClaimSenderContract = `{
	claim, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimTimeout)
	defer cancel()
	rows, err := deps.Store.Pool.Query(claim, expiryClaimQuery, batchSize, fallbackClaim, publisherHold, instance, expiryUndelivered)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (expiredCopy, error) {
		var held expiredCopy
		var sequence int64
		if err := row.Scan(&held.eventID, &held.role, &held.attempt, &sequence, &held.dedupeKey, &held.keptAt, &held.droppedAt,
			&held.failures, &held.claim); err != nil {
			return expiredCopy{}, err
		}
		held.sequence = uint64(sequence)
		return held, nil
	})
}`

func TestExpiryClaimProofControls(t *testing.T) {
	t.Parallel()
	inventory := openRuleProjectInventory(t)
	proof := expiryClaimProof(t, inventory)
	var actual sourcetest.Statement
	var executable []sourcetest.Statement
	for statement := range projectStatements(t, false) {
		if statement.Path != expiryClaimProofPath {
			continue
		}
		if statement.Value == "expiryClaimQuery" {
			actual = statement
		}
		if statement.Function == "claimExpiredCopies" {
			executable = append(executable, statement)
		}
	}
	if actual.SQL == "" {
		t.Fatal("the expiry claim declaration is absent from the production statement inventory")
	}
	if matched, problems := proof(actual); !matched || len(problems) != 0 {
		t.Fatalf("actual expiry claim: matched=%t problems=%v", matched, problems)
	}
	sawClaimSend, sawScalarArgument := false, false
	for _, statement := range executable {
		matched, problems := proof(statement)
		if statement.SQL == actual.SQL {
			sawClaimSend = true
			if !matched || len(problems) != 0 {
				t.Fatalf("executable expiry claim: matched=%t problems=%v", matched, problems)
			}
		} else {
			sawScalarArgument = true
			if matched {
				t.Fatalf("a scalar claim argument acquired the SQL proof: %q", statement.SQL)
			}
		}
	}
	if !sawClaimSend || !sawScalarArgument {
		t.Fatalf("claim inventory is incomplete: executable send=%t scalar argument=%t", sawClaimSend, sawScalarArgument)
	}
	for _, control := range []struct{ name, before, after string }{
		{"blocking_candidate", "for update of pending skip locked", "for update of pending"},
		{"different_update_key_set", "where (event_id, role, keep_attempt) in (", "where (event_id, role, attempt_count) in ("},
		{"different_selected_key_set", "pending.event_id, pending.role, pending.keep_attempt from", "pending.event_id, pending.role, pending.attempt_count from"},
		{"base_assignment", "set next_attempt_at = now() + $2", "set settled_at = now()"},
		{"key_assignment", "set next_attempt_at = now() + $2", "set event_id = event_id + 1"},
		{"index_assignment", "set next_attempt_at = now() + $2", "set received_at = now()"},
		{"copy_assignment", "set next_attempt_at = now() + $2", "set rule_project = null"},
		{"later_source_wait", "from claimed", "from claimed cross join lateral (select key from issues for update) later"},
		{"later_function_wait", "now() + $2", "now() + $2 + dispatch_claim_wait()"},
		{"oldest_due_order", "order by pending.received_at", "order by pending.event_id, pending.role, pending.keep_attempt"},
		{"batch_bound", "limit $1", "limit all"},
		{"publisher_fence", "holder = $4", "holder <> $4"},
		{"ended_pair_fence", "ended.outcome = $5", "ended.outcome <> $5"},
	} {
		t.Run(control.name, func(t *testing.T) {
			statement := actual
			statement.SQL = strings.ReplaceAll(expiryClaimSQLContract, control.before, control.after)
			if statement.SQL == expiryClaimSQLContract {
				t.Fatal("control did not change its SQL input")
			}
			matched, problems := proof(statement)
			if !matched {
				t.Fatal("a broken claimed site fell through to the ordinary writer classifier")
			}
			sourcetest.RequireControl(t, control.name, problems)
		})
	}
	unknown := actual
	unknown.Function, unknown.Value = "unreviewedClaim", ""
	if matched, _ := proof(unknown); matched {
		t.Fatal("an unreviewed consumer acquired the expiry claim property")
	}
	if problems := sourcetest.OrderedWriteProblems(unknown, map[string]bool{expiryClaimProofTable: true},
		map[string][]string{expiryClaimProofTable: {"event_id", "role", "keep_attempt"}}); len(problems) == 0 {
		t.Fatal("the unreviewed oldest-due claim escaped the ordinary ordered-write rule")
	}
}

func TestExpiryClaimSenderBoundaryControls(t *testing.T) {
	t.Parallel()
	if problems := expiryClaimSenderProblems(t, expiryClaimBody(t, expiryClaimSenderContract)); len(problems) != 0 {
		t.Fatal(problems)
	}
	for _, control := range []struct{ name, before, after string }{
		{"borrowed_transaction", "deps.Store.Pool.Query", "tx.Query"},
		{"wider_transaction", "rows, err := deps.Store.Pool.Query", "tx, err := deps.Store.Pool.Begin(claim); defer tx.Rollback(claim); rows, err := tx.Query"},
		{"later_work_before_collect", "return pgx.CollectRows", "loadExpiryPrivateProjects(ctx, deps, nil); return pgx.CollectRows"},
		{"callback_wait", "var held expiredCopy", "loadExpiryPrivateProjects(ctx, deps, nil); var held expiredCopy"},
		{"unconsumed_rows", "return pgx.CollectRows(rows,", "return collectOneRow(rows,"},
		{"swallowed_collect_error", "return pgx.CollectRows(rows,", "return ignoreCollectError(rows,"},
		{"borrowed_queryer", "deps.Store.Pool.Query", "owner.Query"},
	} {
		t.Run(control.name, func(t *testing.T) {
			body := strings.ReplaceAll(expiryClaimSenderContract, control.before, control.after)
			if body == expiryClaimSenderContract {
				t.Fatal("control did not change its AST input")
			}
			sourcetest.RequireControl(t, control.name, expiryClaimSenderProblems(t, expiryClaimBody(t, body)))
		})
	}
}

func TestExpiryClaimConsumerControls(t *testing.T) {
	t.Parallel()
	const pkg = "github.com/sjawhar/envoy/internal/dispatch/outbox"
	const fixture = `package outbox
const expiryClaimQuery = "select 1"
type Pool struct{}
func (Pool) Query(ctx int, query string) {}
func claimExpiredCopies() { Pool{}.Query(0, expiryClaimQuery) }
type Outbox struct{}
func (*Outbox) keepExpiredCopiesAgain() { claimExpiredCopies() }
`
	for _, control := range []struct{ name, extra string }{
		{"reviewed", ""},
		{"unreviewed_sql_send", "func other() { Pool{}.Query(0, expiryClaimQuery) }"},
		{"aliased_sql", "var copied = expiryClaimQuery"},
		{"unreviewed_claim_call", "func other() { claimExpiredCopies() }"},
		{"stored_claim_function", "var later = claimExpiredCopies"},
	} {
		t.Run(control.name, func(t *testing.T) {
			graph := sourceInventoryLockGraph(t, map[string]string{pkg: fixture + control.extra}, pkg)
			sender := graph.named["outbox.claimExpiredCopies"]
			caller := graph.named["outbox.Outbox.keepExpiredCopiesAgain"]
			send, call := ownCalls(sender)[0], ownCalls(caller)[0]
			problems := expiryClaimConsumerProblems(graph, sender, send, caller, call)
			if control.extra == "" {
				if len(problems) != 0 {
					t.Fatal(problems)
				}
			} else {
				sourcetest.RequireControl(t, control.name, problems)
			}
		})
	}
}

func TestExpiryClaimSchemaControls(t *testing.T) {
	t.Parallel()
	inventory := openRuleProjectInventory(t)
	actual := readExpiryClaimSchema(t, inventory)
	if problems := expiryClaimSchemaProblems(actual); len(problems) != 0 {
		t.Fatalf("installed schema: %v", problems)
	}
	for _, control := range []struct {
		name   string
		change func(*expiryClaimSchema)
	}{
		{"different_primary_key", func(s *expiryClaimSchema) { s.keys = []string{"event_id", "role"} }},
		{"unique_claim_index", func(s *expiryClaimSchema) {
			s.indexes = append(s.indexes, "create unique index claim_collision on public.outbox_role_copy_expiries (next_attempt_at)")
		}},
		{"expression_claim_index", func(s *expiryClaimSchema) {
			s.indexes = append(s.indexes, "create unique index claim_collision on public.outbox_role_copy_expiries ((date_trunc('day', next_attempt_at at time zone 'UTC')))")
		}},
		{"partial_claim_index", func(s *expiryClaimSchema) {
			s.indexes[1] = "create index claim_partial on public.outbox_role_copy_expiries (received_at) where next_attempt_at is null"
		}},
		{"firing_source_trigger", func(s *expiryClaimSchema) {
			s.triggers = append(s.triggers, expiryClaimTrigger{catalogTrigger: catalogTrigger{table: expiryClaimProofTable, name: "wait", kind: 17, enabled: true, columns: []string{"next_attempt_at"}}})
		}},
		{"all_column_trigger", func(s *expiryClaimSchema) {
			s.triggers = append(s.triggers, expiryClaimTrigger{catalogTrigger: catalogTrigger{table: expiryClaimProofTable, name: "wait", kind: 17, enabled: true}})
		}},
		{"later_source_dependency", func(s *expiryClaimSchema) { s.leaf = false }},
		{"generated_column_dependency", func(s *expiryClaimSchema) { s.relations = append(s.relations, "generated column") }},
		{"claim_foreign_key", func(s *expiryClaimSchema) {
			s.constraints = append(s.constraints, expiryClaimConstraint{name: "wait", kind: "f", own: true, keys: []string{"next_attempt_at"}})
		}},
		{"check_function_wait", func(s *expiryClaimSchema) {
			s.constraints = append(s.constraints, expiryClaimConstraint{name: "wait", kind: "c", own: true, definition: "CHECK (dispatch_claim_wait(next_attempt_at))"})
		}},
	} {
		t.Run(control.name, func(t *testing.T) {
			changed := actual
			changed.indexes = slices.Clone(actual.indexes)
			changed.constraints = slices.Clone(actual.constraints)
			changed.triggers = slices.Clone(actual.triggers)
			changed.relations = slices.Clone(actual.relations)
			control.change(&changed)
			sourcetest.RequireControl(t, control.name, expiryClaimSchemaProblems(changed))
		})
	}
	t.Run("builtin_not_null_is_local", func(t *testing.T) {
		changed := actual
		changed.constraints = append(slices.Clone(actual.constraints), expiryClaimConstraint{
			name: "claim_not_null", kind: "n", own: true, validated: true, keys: []string{"next_attempt_at"},
		})
		if problems := expiryClaimSchemaProblems(changed); len(problems) != 0 {
			t.Fatal(problems)
		}
	})
	t.Run("unchanged_fk_keys_do_not_wait", func(t *testing.T) {
		changed := actual
		changed.constraints = append(slices.Clone(actual.constraints), expiryClaimConstraint{
			name: "event_fk", kind: "f", own: true, keys: []string{"event_id"},
		})
		changed.triggers = append(slices.Clone(actual.triggers), expiryClaimTrigger{
			catalogTrigger: catalogTrigger{table: expiryClaimProofTable, name: "RI_constraint", function: "RI_FKey_check_upd", kind: 17, enabled: true},
			internal:       true, builtin: true, constraint: "event_fk",
		})
		if problems := expiryClaimSchemaProblems(changed); len(problems) != 0 {
			t.Fatal(problems)
		}
		changed.triggers[len(changed.triggers)-1].builtin = false
		sourcetest.RequireControl(t, "nonbuiltin_fk_function", expiryClaimSchemaProblems(changed))
	})
}

func TestExpiryClaimSystemPoolControls(t *testing.T) {
	t.Parallel()
	graph := copyLockGraph(t)
	guard := keyedWriteGuardOver(graph, nil, nil)
	for _, fn := range graph.functions {
		guard.reached[fn] = true
	}
	guard.traceOwnerHandles()
	t.Run("unrelated_by_value_resolver_copy", func(t *testing.T) {
		if problems := expiryClaimSystemPoolProblems(t, graph, guard); len(problems) != 0 {
			t.Fatal(problems)
		}
	})
	for _, control := range []struct{ name, replacement string }{
		{"request_pool_alternative", "requestPool"},
		{"borrowed_transaction_alternative", "tx"},
	} {
		t.Run(control.name, func(t *testing.T) {
			changed := *guard
			changed.stores = maps.Clone(guard.stores)
			found := false
			for variable, writes := range guard.stores {
				for index, write := range writes {
					call, ok := write.value.(*ast.CallExpr)
					if !ok || write.fn.name != "main.startupState.startOutbox" || calledFunctionName(graph, call) != "store.Pool.Outbox" {
						continue
					}
					alternatives := slices.Clone(writes)
					alternatives[index].value = ast.NewIdent(control.replacement)
					changed.stores[variable] = alternatives
					found = true
				}
			}
			if !found {
				t.Fatal("the real outbox pool producer was not resolved")
			}
			sourcetest.RequireControl(t, control.name, expiryClaimSystemPoolProblems(t, graph, &changed))
		})
	}
	constructor := guard.objects[graph.named["outbox.New"]]
	publisher := graph.info.Uses[guard.sites[constructor][0].call.Args[0].(*ast.Ident)].(*types.Var)
	storeField := expiryClaimField(graph, "Deps", "Store")
	var resolver guardStore
	for _, write := range guard.stores[storeField] {
		if write.fn != graph.named["main.startupState.roleHolderDeps"] {
			if resolver.fn != nil {
				t.Fatal("more than one resolver Store writer")
			}
			resolver = write
		}
	}
	if resolver.fn == nil {
		t.Fatal("the unrelated resolver Store writer was not resolved")
	}
	copyAssignment, ok := resolver.fn.body.List[0].(*ast.AssignStmt)
	if !ok || len(copyAssignment.Lhs) != 1 || len(copyAssignment.Rhs) != 1 {
		t.Fatal("the resolver's value copy was not resolved")
	}
	copyName := copyAssignment.Lhs[0].(*ast.Ident)
	copied := graph.info.Defs[copyName].(*types.Var)
	captured := graph.info.Uses[copyAssignment.Rhs[0].(*ast.Ident)].(*types.Var)
	for _, control := range []struct {
		name   string
		change func(*lockGraph, *keyedWriteGuard)
	}{
		{"publisher_store_mutation", func(_ *lockGraph, changed *keyedWriteGuard) {
			changed.stores[storeField] = append(slices.Clone(guard.stores[storeField]),
				guardStore{fn: graph.named["main.startupState.startOutbox"], value: resolver.value, result: -1})
		}},
		{"publisher_dependency_escape", func(changed *lockGraph, _ *keyedWriteGuard) {
			changed.info.Uses[ast.NewIdent("escapedPublisher")] = publisher
		}},
		{"resolver_copy_escape", func(changed *lockGraph, _ *keyedWriteGuard) {
			changed.info.Uses[ast.NewIdent("escapedResolver")] = copied
		}},
		{"resolver_source_escape", func(changed *lockGraph, _ *keyedWriteGuard) {
			changed.info.Uses[ast.NewIdent("escapedSource")] = captured
		}},
		{"resolver_pointer_copy", func(changed *lockGraph, _ *keyedWriteGuard) {
			changed.info.Types[copyAssignment.Rhs[0]] = types.TypeAndValue{Type: types.NewPointer(captured.Type())}
		}},
		{"resolver_copy_reassigned", func(_ *lockGraph, changed *keyedWriteGuard) {
			changed.stores[copied] = append(slices.Clone(guard.stores[copied]),
				guardStore{fn: resolver.fn, value: copyAssignment.Rhs[0], result: -1})
		}},
		{"resolver_writer_function_missing", func(_ *lockGraph, changed *keyedWriteGuard) {
			changed.stores[storeField] = append(slices.Clone(guard.stores[storeField]),
				guardStore{value: resolver.value, result: -1})
		}},
		{"resolver_writer_body_missing", func(_ *lockGraph, changed *keyedWriteGuard) {
			changed.stores[storeField] = append(slices.Clone(guard.stores[storeField]),
				guardStore{fn: &lockFunction{}, value: resolver.value, result: -1})
		}},
	} {
		t.Run(control.name, func(t *testing.T) {
			changedGraph := *graph
			info := *graph.info
			info.Uses, info.Types = maps.Clone(graph.info.Uses), maps.Clone(graph.info.Types)
			changedGraph.info = &info
			changed := *guard
			changed.graph = &changedGraph
			changed.stores = maps.Clone(guard.stores)
			control.change(&changedGraph, &changed)
			sourcetest.RequireControl(t, control.name, expiryClaimSystemPoolProblems(t, &changedGraph, &changed))
		})
	}
}

func expiryClaimProof(t *testing.T, inventory *ruleProjectInventory) func(s sourcetest.Statement) (bool, []string) {
	t.Helper()
	graph := copyLockGraph(t)
	problems := expiryClaimSourceProblems(t, graph)
	claimSQL := sourcetest.SQLWhitespace.ReplaceAllString(strings.ToLower(graph.constants["outbox.expiryClaimQuery"]), " ")
	problems = append(problems, expiryClaimSchemaProblems(readExpiryClaimSchema(t, inventory))...)
	return func(statement sourcetest.Statement) (bool, []string) {
		if statement.Path != expiryClaimProofPath ||
			!(statement.Function == "" && statement.Value == "expiryClaimQuery" ||
				statement.Function == "claimExpiredCopies" && statement.Value == "" && statement.SQL == claimSQL) {
			return false, nil
		}
		out := slices.Clone(problems)
		out = append(out, expiryClaimSQLProblems(statement.SQL)...)
		for index := range out {
			out[index] = statement.Site() + ": expiry claim proof: " + out[index]
		}
		return true, out
	}
}

func expiryClaimSQLProblems(sql string) []string {
	actual, err := sourcetest.ParseSQL(sql)
	if err != nil {
		return []string{"unresolved complete claim SQL: " + err.Error()}
	}
	expected, err := sourcetest.ParseSQL(expiryClaimSQLContract)
	if err != nil {
		return []string{"invalid expiry claim contract: " + err.Error()}
	}
	if !lookupRepairTreesEqual(actual.ProtoReflect(), expected.ProtoReflect()) {
		return []string{"statement differs from the full-PK, next_attempt_at-only, oldest-due bounded SKIP LOCKED claim with both fences and no later dependency"}
	}
	return nil
}

func expiryClaimBody(t *testing.T, body string) *ast.BlockStmt {
	t.Helper()
	source := sourceInventoryFixture(t, "package control; func claim() "+body)
	return source.File.Decls[0].(*ast.FuncDecl).Body
}

func expiryClaimSenderProblems(t *testing.T, body *ast.BlockStmt) []string {
	t.Helper()
	if priorityPageSourceShape(body) != priorityPageSourceShape(expiryClaimBody(t, expiryClaimSenderContract)) {
		return []string{"claim must send once on its pool and return the full pgx.CollectRows result, with a Scan-only callback and no borrowed/wider transaction or follow-up while rows are open"}
	}
	return nil
}

func expiryClaimConsumerProblems(graph *lockGraph, sender *lockFunction, send *ast.CallExpr, caller *lockFunction, call *ast.CallExpr) []string {
	var problems []string
	query, ok := send.Args[1].(*ast.Ident)
	if !ok || graph.info.Uses[query] == nil {
		return []string{"claim SQL argument is not the reviewed typed constant"}
	}
	var object *types.Func
	for declared, fn := range graph.declared {
		if fn == sender {
			object = declared
		}
	}
	if object == nil {
		return []string{"claim sender has no typed declaration"}
	}
	claimReference, ok := call.Fun.(*ast.Ident)
	if !ok || graph.info.Uses[claimReference] != object {
		return []string{"claim caller does not directly call the reviewed typed sender"}
	}
	queryUses, claimUses := 0, 0
	for _, source := range graph.sources {
		ast.Inspect(source.File, func(node ast.Node) bool {
			identifier, ok := node.(*ast.Ident)
			if !ok {
				return true
			}
			switch graph.info.Uses[identifier] {
			case graph.info.Uses[query]:
				queryUses++
				if identifier != query {
					problems = append(problems, graph.line(source, identifier)+": unreviewed reference to expiry claim SQL")
				}
			case object:
				claimUses++
				if identifier != claimReference {
					problems = append(problems, graph.line(source, identifier)+": unreviewed reference to claimExpiredCopies")
				}
			}
			return true
		})
	}
	if queryUses != 1 || claimUses != 1 || caller == nil {
		problems = append(problems, fmt.Sprintf("claim consumers are not the single reviewed send and call: SQL=%d sender=%d", queryUses, claimUses))
	}
	return problems
}

func expiryClaimSourceProblems(t *testing.T, graph *lockGraph) []string {
	t.Helper()
	sender := graph.named["outbox.claimExpiredCopies"]
	caller := graph.named["outbox.Outbox.keepExpiredCopiesAgain"]
	pathOf := func(fn *lockFunction) string {
		path := ruleProjectPath(fn.source.Path)
		if filepath.IsAbs(path) {
			relative, err := filepath.Rel(graph.root, fn.source.Path)
			if err != nil {
				return ""
			}
			path = filepath.ToSlash(relative)
		}
		return path
	}
	if sender == nil || caller == nil || pathOf(sender) != expiryClaimProofPath || pathOf(caller) != expiryClaimProofPath {
		return []string{"the reviewed claim sender or caller is missing"}
	}
	problems := expiryClaimSenderProblems(t, sender.body)
	if len(problems) != 0 {
		return problems
	}
	constants, err := sourcetest.ExactStringConstants(graph.sources)
	if err != nil {
		return append(problems, "unresolved claim constants: "+err.Error())
	}
	builders := sourcetest.StringBuilders(graph.sources)
	var send *ast.CallExpr
	for _, dispatch := range sourcetest.SQLDispatches(sender.body, sender.pkg, constants, builders, nil, graph.info) {
		if dispatch.Call == nil || dispatch.Err != nil || dispatch.Consumer != "outbox.expiryClaimQuery" {
			problems = append(problems, fmt.Sprintf("unresolved or unreviewed claim dispatch: consumer=%q error=%v", dispatch.Consumer, dispatch.Err))
			continue
		}
		if send != nil && send != dispatch.Call {
			problems = append(problems, "claim has more than one executable send")
		}
		send = dispatch.Call
		problems = append(problems, expiryClaimSQLProblems(dispatch.SQL)...)
	}
	var call *ast.CallExpr
	for _, candidate := range ownCalls(caller) {
		if calledFunctionName(graph, candidate) == sender.name {
			if call != nil {
				problems = append(problems, "reviewed caller claims more than once")
			}
			call = candidate
		}
	}
	if send == nil || call == nil {
		return append(problems, "the real claim send or its reviewed caller was not resolved")
	}
	problems = append(problems, expiryClaimConsumerProblems(graph, sender, send, caller, call)...)
	guard := keyedWriteGuardOver(graph, nil, nil)
	for _, fn := range graph.functions {
		guard.reached[fn] = true
	}
	guard.traceOwnerHandles()
	origin := guard.queryerSources(sender, send)
	if origin.transaction || origin.unfollowed || origin.pool == "" || calledFunctionName(graph, send) != "store.Pool.Query" {
		problems = append(problems, "claim send is not directly on the typed store pool: "+fmt.Sprint(origin))
	}
	for _, call := range ownCalls(sender) {
		switch types.ExprString(call.Fun) {
		case "context.WithTimeout", "context.WithoutCancel", "pgx.CollectRows":
			selector := call.Fun.(*ast.SelectorExpr)
			object := graph.info.Uses[selector.Sel]
			path := "context"
			if selector.Sel.Name == "CollectRows" {
				path = "github.com/jackc/pgx/v5"
			}
			if object == nil || object.Pkg() == nil || object.Pkg().Path() != path || object.Name() != selector.Sel.Name {
				problems = append(problems, "claim context/collector resolves to an unreviewed implementation")
			}
		}
	}
	for _, expression := range []struct {
		node       ast.Expr
		kind, path string
	}{
		{send.Args[1], "expiryClaimQuery", "github.com/sjawhar/envoy/internal/dispatch/outbox"},
		{send.Args[2], "batchSize", "github.com/sjawhar/envoy/internal/dispatch/outbox"},
		{send.Args[3], "fallbackClaim", "github.com/sjawhar/envoy/internal/dispatch/outbox"},
		{send.Args[4], "publisherHold", "github.com/sjawhar/envoy/internal/dispatch/outbox"},
		{send.Args[6], "expiryUndelivered", "github.com/sjawhar/envoy/internal/dispatch/outbox"},
		{sender.body.List[0].(*ast.AssignStmt).Rhs[0].(*ast.CallExpr).Args[1], "claimTimeout", "github.com/sjawhar/envoy/internal/dispatch/outbox"},
	} {
		identifier, ok := expression.node.(*ast.Ident)
		if !ok {
			problems = append(problems, "claim parameter is not the reviewed typed "+expression.kind)
			continue
		}
		object := graph.info.Uses[identifier]
		if object == nil || object.Pkg() == nil || object.Pkg().Path() != expression.path || object.Name() != expression.kind || object.Parent() != object.Pkg().Scope() {
			problems = append(problems, "claim parameter is not the reviewed package declaration "+expression.kind)
			continue
		}
		value, known := object.(*types.Const)
		if !known {
			problems = append(problems, "claim parameter has unresolved runtime alternatives: "+expression.kind)
			continue
		}
		switch expression.kind {
		case "batchSize", "fallbackClaim", "claimTimeout":
			if value.Val().Kind() != constant.Int || constant.Sign(value.Val()) <= 0 {
				problems = append(problems, "claim bound is not a finite positive constant: "+expression.kind)
			}
		case "publisherHold":
			if value.Val().Kind() != constant.String || constant.StringVal(value.Val()) == "" {
				problems = append(problems, "claim publisher hold is not a nonempty constant")
			}
		case "expiryUndelivered":
			if value.Val().Kind() != constant.String || constant.StringVal(value.Val()) != "undelivered" {
				problems = append(problems, "claim ended-pair fence no longer tests undelivered")
			}
		}
	}
	if len(caller.body.List) < 3 || priorityPageSourceShape(&ast.BlockStmt{List: caller.body.List[:3]}) !=
		priorityPageSourceShape(expiryClaimBody(t, `{
		deps, instance := o.deps, o.instance
		if deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) { return false, false }
		claimed, err := claimExpiredCopies(ctx, deps, instance)
	}`)) {
		problems = append(problems, "caller no longer claims before its follow-up work on unchanged outbox dependencies")
	}
	problems = append(problems, expiryClaimSystemPoolProblems(t, graph, guard)...)
	return problems
}

func expiryClaimSystemPoolProblems(t *testing.T, graph *lockGraph, guard *keyedWriteGuard) []string {
	t.Helper()
	var problems []string
	constructor := graph.named["outbox.New"]
	helper := graph.named["main.startupState.roleHolderDeps"]
	startup := graph.named["main.startupState.startOutbox"]
	if constructor == nil || helper == nil || startup == nil {
		return []string{"the actual outbox system-pool construction path is missing"}
	}
	if priorityPageSourceShape(helper.body) != priorityPageSourceShape(expiryClaimBody(t, `{
		deps := outbox.Deps{Store: database}
		if startup.natsClient != nil {
			holders := roles.NewBuckets(startup.natsClient, startup.boot.RoleHolderWindows)
			deps.RoleClaims, deps.Sessions = holders, holders
		}
		return deps
	}`)) {
		problems = append(problems, "outbox dependency builder no longer preserves the supplied store")
	}
	newObject, helperObject := guard.objects[constructor], guard.objects[helper]
	sites := guard.sites[newObject]
	if len(sites) != 1 || sites[0].fn != startup || len(sites[0].call.Args) != 1 {
		return append(problems, "outbox has an unreviewed constructor consumer")
	}
	newCall := sites[0].call
	allowedReference, ok := newCall.Fun.(*ast.SelectorExpr)
	if !ok {
		return append(problems, "outbox constructor is not called directly")
	}
	for identifier, object := range graph.info.Uses {
		if object == newObject && identifier != allowedReference.Sel {
			problems = append(problems, "outbox constructor escapes through an unreviewed reference")
		}
	}
	storeField := expiryClaimField(graph, "Deps", "Store")
	dependenciesField := expiryClaimField(graph, "Outbox", "deps")
	if storeField == nil || dependenciesField == nil || helperObject == nil || newObject == nil {
		return append(problems, "outbox dependencies have unresolved typed fields or builders")
	}
	depsType := dependenciesField.Type()
	if _, value := depsType.Underlying().(*types.Struct); !value ||
		namedTypeOf(depsType) != "github.com/sjawhar/envoy/internal/dispatch/outbox.Deps" ||
		newObject.Signature().Params().Len() != 1 || !types.Identical(newObject.Signature().Params().At(0).Type(), depsType) ||
		helperObject.Signature().Params().Len() != 1 || !types.Identical(helperObject.Signature().Params().At(0).Type(), storeField.Type()) ||
		helperObject.Signature().Results().Len() != 1 || !types.Identical(helperObject.Signature().Results().At(0).Type(), depsType) {
		return append(problems, "outbox construction no longer copies the typed dependency value")
	}
	publisherReference, ok := newCall.Args[0].(*ast.Ident)
	if !ok {
		return append(problems, "outbox constructor's dependencies are not a local value")
	}
	publisher, ok := graph.info.Uses[publisherReference].(*types.Var)
	if !ok || publisher.Parent() == publisher.Pkg().Scope() || !types.Identical(publisher.Type(), depsType) {
		return append(problems, "outbox constructor's dependencies are not a separate typed local value")
	}
	publisherUses := map[*ast.Ident]bool{publisherReference: true}
	ast.Inspect(startup.body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			for _, target := range node.Lhs {
				selector, ok := target.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				reference, ok := selector.X.(*ast.Ident)
				selection := graph.info.Selections[selector]
				if ok && graph.info.Uses[reference] == publisher && selection != nil &&
					selection.Kind() == types.FieldVal && selection.Obj() != storeField && len(selection.Index()) == 1 && !selection.Indirect() {
					publisherUses[reference] = true
				}
			}
		}
		return true
	})
	for reference, object := range graph.info.Uses {
		if object == publisher && !publisherUses[reference] {
			problems = append(problems, "publisher dependencies escape their direct field writes and constructor")
		}
	}
	stored := func(expression ast.Expr) (guardStore, bool) {
		var variable *types.Var
		switch expression := expression.(type) {
		case *ast.Ident:
			variable, _ = graph.info.Uses[expression].(*types.Var)
		case *ast.SelectorExpr:
			if selection := graph.info.Selections[expression]; selection != nil && selection.Kind() == types.FieldVal {
				variable, _ = selection.Obj().(*types.Var)
			}
		}
		if variable == nil || len(guard.stores[variable.Origin()]) != 1 {
			return guardStore{}, false
		}
		return guard.stores[variable.Origin()][0], true
	}
	deps, ok := stored(newCall.Args[0])
	if !ok || deps.fn != startup || deps.result != -1 {
		return append(problems, "outbox constructor's dependencies have unresolved alternatives")
	}
	build, ok := deps.value.(*ast.CallExpr)
	if !ok || calledFunctionName(graph, build) != helper.name || len(build.Args) != 1 {
		return append(problems, "outbox does not receive its reviewed dependency builder's store")
	}
	address, ok := build.Args[0].(*ast.UnaryExpr)
	if !ok || address.Op != token.AND {
		return append(problems, "outbox does not receive a separate store value")
	}
	literal, ok := address.X.(*ast.CompositeLit)
	if !ok || namedTypeOf(graph.info.TypeOf(literal)) != "github.com/sjawhar/envoy/internal/dispatch/store.Store" || len(literal.Elts) != 1 {
		return append(problems, "outbox store is not the reviewed typed pool-only store")
	}
	field, ok := literal.Elts[0].(*ast.KeyValueExpr)
	if !ok || types.ExprString(field.Key) != "Pool" {
		return append(problems, "outbox store does not receive its separate pool")
	}
	pool, ok := stored(field.Value)
	if !ok || pool.fn != startup || pool.result != 0 {
		return append(problems, "outbox pool has unresolved alternatives")
	}
	open, ok := pool.value.(*ast.CallExpr)
	if !ok || calledFunctionName(graph, open) != "store.Pool.Outbox" || len(open.Args) != 0 {
		return append(problems, "outbox store does not use the system-only separate outbox pool")
	}
	receiver := open.Fun.(*ast.SelectorExpr).X
	poolReference, ok := receiver.(*ast.SelectorExpr)
	if !ok {
		return append(problems, "separate outbox pool has an unresolved source store")
	}
	storeReference, ok := stored(poolReference.X)
	if !ok || storeReference.fn != startup || storeReference.result != -1 {
		return append(problems, "outbox's source store has unresolved alternatives")
	}
	bootStore, ok := stored(storeReference.value)
	openDatabase := graph.named["main.startupState.openDatabase"]
	if !ok || openDatabase == nil || bootStore.fn != openDatabase || bootStore.result != -1 {
		return append(problems, "outbox no longer receives the boot's system database field")
	}
	openedStore, ok := stored(bootStore.value)
	if !ok || openedStore.fn != openDatabase || openedStore.result != 0 {
		return append(problems, "boot's system database has unresolved producers")
	}
	openServer, ok := openedStore.value.(*ast.CallExpr)
	if !ok || calledFunctionName(graph, openServer) != "main.openServerStore" {
		return append(problems, "boot's system database no longer comes from openServerStore")
	}
	for _, fn := range []*lockFunction{startup, openDatabase, constructor, helper} {
		ast.Inspect(fn.body, func(node ast.Node) bool {
			assignment, ok := node.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for _, target := range assignment.Lhs {
				selector, ok := target.(*ast.SelectorExpr)
				if ok && selector.Sel.Name == "Pool" && namedTypeOf(graph.info.TypeOf(selector.X)) == "github.com/sjawhar/envoy/internal/dispatch/store.Store" {
					problems = append(problems, fn.name+": source store's pool is reassigned")
				}
			}
			return true
		})
	}
	for _, contract := range []struct{ name, body string }{
		{"store.Pool.Outbox", `{
			opened, err := p.separate(&p.outbox, p.sizes.Outbox, "events outbox", "")
			if err != nil { return nil, err }
			return NewPool(opened), nil
		}`},
		{"store.NewPool", `{ return &Pool{pool: pool, sizes: productionPoolSizes} }`},
		{"main.openServerStore", `{
			var opts []store.OpenOption
			if boot.PoolBudget > 0 { opts = append(opts, store.WithPoolBudget(boot.PoolBudget)) }
			if boot.PoolIdle > 0 { opts = append(opts, store.WithMaxConnIdleTime(boot.PoolIdle)) }
			database, err := store.Open(ctx, boot.DatabaseURL, opts...)
			if err != nil { return nil, err }
			if boot.PoolBudget > 0 {
				sizes := database.Pool.Sizes()
				slog.Info("dispatch: pools scaled to the test connection budget", "budget", boot.PoolBudget,
					"request", sizes.Request, "system", sizes.System, "rooms", sizes.Rooms, "room_appends", sizes.RoomAppends, "leases", sizes.Leases,
					"outbox", sizes.Outbox, "compaction", sizes.Compaction, "text_trees", sizes.TextTrees, "horizon", sizes.Horizon)
			}
			return database, nil
		}`},
		{"store.hold", `{
			state, ok := ctx.Value(holdingKey{}).(*holding)
			if !ok { return nil }
			state.connection.Store(true)
			return sync.OnceFunc(func() {
				state.connection.Store(false)
				state.wrote.Store(false)
			})
		}`},
		{"store.trackedRows.Close", `{
			defer r.release()
			r.Rows.Close()
		}`},
		{"store.trackedRows.Next", `{
			if r.Rows.Next() { return true }
			r.release()
			return false
		}`},
		{"store.trackedRows.Scan", `{
			err := r.Rows.Scan(dest...)
			if err != nil { r.release() }
			return err
		}`},
		{"store.trackedRows.Values", `{
			values, err := r.Rows.Values()
			if err != nil { r.release() }
			return values, err
		}`},
		{"store.Pool.separate", `{
			if p.request != nil { return nil, p.refuseOnRequest("the " + name + " pool") }
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.closed { return nil, ErrPoolClosed }
			return p.openSeparateLocked(field, size, name, applicationName)
		}`},
		{"store.Pool.openSeparateLocked", `{
			if *field != nil { return *field, nil }
			config := p.pool.Config().Copy()
			config.MaxConns = size
			config.MinConns = 0
			config.MinIdleConns = 0
			if applicationName != "" {
				if config.ConnConfig.RuntimeParams == nil { config.ConnConfig.RuntimeParams = make(map[string]string) }
				config.ConnConfig.RuntimeParams["application_name"] = applicationName
			}
			opened, err := pgxpool.NewWithConfig(context.Background(), config)
			if err != nil { return nil, fmt.Errorf("open %s pool: %w", name, err) }
			*field = opened
			return opened, nil
		}`},
		{"store.Pool.Query", `{
			if err := p.guard(ctx); err != nil { return nil, err }
			return p.query(ctx, false, sql, args)
		}`},
		{"store.Pool.query", `{
			target, settings, err := p.route(ctx, asOwner)
			if err != nil { return nil, err }
			if cut, ok := asof.CutFrom(ctx); ok { return target.queryAtCut(ctx, cut, settings, sql, args) }
			if settings != nil { return target.queryViewed(ctx, settings, sql, args) }
			rows, err := target.pool.Query(ctx, sql, args...)
			if err != nil { return nil, err }
			release := hold(ctx)
			if release == nil { return rows, nil }
			return &trackedRows{Rows: rows, release: release}, nil
		}`},
		{"store.Pool.route", `{
			if p.request == nil { return p, nil, nil }
			viewed, ok := ctx.Value(viewerKey{}).(*viewerContext)
			if !ok {
				if isSystemWork(ctx) { return p.request.system, nil, nil }
				return nil, nil, ErrNoViewer
			}
			if viewed.err != nil { return nil, nil, viewed.err }
			settings := &viewed.settings[p.request.form]
			if asOwner && settings.runsAsRequestRole() && !settings.readsEveryRow() {
				settings = &viewed.settings[asOwnerRead]
			}
			return p, settings, nil
		}`},
		{"outbox.New", `{
			host, err := os.Hostname()
			if err != nil { host = "unknown-host" }
			if deps.held == nil { deps.held = newHeldCopies(clock.Real()) }
			deps.held.register(deps.Metrics)
			o := &Outbox{
				deps: deps, instance: uuid.New(), token: fmt.Sprintf("%s/%d", host, os.Getpid()),
				wake: make(chan struct{}, 1), standbyWake: make(chan struct{}, 1), clock: clock.Real(),
			}
			if deps.Clock != nil { o.clock = deps.Clock }
			if deps.KeptLanes != nil {
				o.deps.KeptLanes = boundedKeptLanes{reader: deps.KeptLanes, clock: &o.clock}
			}
			return o
		}`},
	} {
		fn := graph.named[contract.name]
		if fn == nil || priorityPageSourceShape(fn.body) != priorityPageSourceShape(expiryClaimBody(t, contract.body)) {
			problems = append(problems, contract.name+": no longer constructs a fresh system pool")
		}
	}
	resolverShape := priorityPageSourceShape(expiryClaimBody(t, `{
		deps := recipientDeps
		deps.Store = system
		return outbox.SelectWriteDestinations(ctx, deps, ids)
	}`))
	isolatedResolverCopy := func(write guardStore) bool {
		if write.fn == nil || write.fn.body == nil || write.result != -1 || priorityPageSourceShape(write.fn.body) != resolverShape {
			return false
		}
		copy := write.fn.body.List[0].(*ast.AssignStmt)
		mutation := write.fn.body.List[1].(*ast.AssignStmt)
		target := mutation.Lhs[0].(*ast.SelectorExpr)
		local, localOK := graph.info.Defs[copy.Lhs[0].(*ast.Ident)].(*types.Var)
		source, sourceOK := graph.info.Uses[copy.Rhs[0].(*ast.Ident)].(*types.Var)
		selection := graph.info.Selections[target]
		if !localOK || !sourceOK || local.Parent() == local.Pkg().Scope() || source.Parent() == source.Pkg().Scope() ||
			!types.Identical(local.Type(), depsType) || !types.Identical(source.Type(), depsType) ||
			!types.Identical(graph.info.TypeOf(copy.Rhs[0]), depsType) ||
			selection == nil || selection.Kind() != types.FieldVal || selection.Obj() != storeField || selection.Indirect() ||
			graph.info.Uses[target.X.(*ast.Ident)] != local || mutation.Rhs[0] != write.value {
			return false
		}
		localStores := guard.stores[local]
		if len(localStores) != 1 || localStores[0].fn != write.fn || localStores[0].result != -1 || localStores[0].value != copy.Rhs[0] {
			return false
		}
		origin, ok := stored(copy.Rhs[0])
		if !ok || origin.result != -1 {
			return false
		}
		producer, ok := origin.value.(*ast.CallExpr)
		if !ok || producer == build || calledFunctionName(graph, producer) != helper.name || len(producer.Args) != 1 {
			return false
		}
		found := false
		for _, site := range guard.sites[helperObject] {
			if site.fn == origin.fn && site.call == producer && site.shift == 0 {
				found = true
			}
		}
		if !found {
			return false
		}
		send := write.fn.body.List[2].(*ast.ReturnStmt).Results[0].(*ast.CallExpr)
		resolver := guard.objects[graph.named["outbox.SelectWriteDestinations"]]
		callee, shift := guard.namedCallee(send)
		if resolver == nil || callee != resolver || shift != 0 || resolver.Signature().Params().Len() != 3 ||
			!types.Identical(resolver.Signature().Params().At(1).Type(), depsType) ||
			graph.info.Uses[send.Args[1].(*ast.Ident)] != local {
			return false
		}
		found = false
		for _, site := range guard.sites[resolver] {
			if site.fn == write.fn && site.call == send && site.shift == 0 {
				found = true
			}
		}
		if !found {
			return false
		}
		for reference, object := range graph.info.Uses {
			if object == local && reference != target.X && reference != send.Args[1] ||
				object == source && reference != copy.Rhs[0] {
				return false
			}
		}
		return true
	}
	storeCopies, dependencyCopies := 0, 0
	for variable, writes := range guard.stores {
		if variable != storeField && variable != dependenciesField {
			continue
		}
		for _, write := range writes {
			switch variable {
			case storeField:
				if write.fn == helper {
					storeCopies++
					reference, ok := write.value.(*ast.Ident)
					if !ok || write.result != -1 || graph.info.Uses[reference] != helperObject.Signature().Params().At(0) {
						problems = append(problems, "outbox dependency builder has an unreviewed Store source")
					}
				} else if !isolatedResolverCopy(write) {
					problems = append(problems, "outbox Store has an unreviewed writer or escaping dependency copy")
				}
			case dependenciesField:
				dependencyCopies++
				if write.fn != constructor || types.ExprString(write.value) != "deps" {
					problems = append(problems, "outbox dependencies have an unreviewed writer")
				}
			}
		}
	}
	if storeCopies != 1 || dependencyCopies != 1 {
		problems = append(problems, fmt.Sprintf("outbox store provenance is incomplete: stores=%d dependency copies=%d", storeCopies, dependencyCopies))
	}
	for _, fn := range graph.functions {
		if strings.HasPrefix(fn.name, "store.trackedRows.") && !slices.Contains([]string{
			"store.trackedRows.Close", "store.trackedRows.Next", "store.trackedRows.Scan", "store.trackedRows.Values",
		}, fn.name) {
			problems = append(problems, fn.name+": unreviewed claim cursor override")
		}
	}
	return problems
}

func expiryClaimField(graph *lockGraph, name, field string) *types.Var {
	for _, object := range graph.info.Defs {
		named, ok := object.(*types.TypeName)
		if !ok || named.Pkg() == nil || named.Pkg().Path() != "github.com/sjawhar/envoy/internal/dispatch/outbox" || named.Name() != name {
			continue
		}
		record, ok := named.Type().Underlying().(*types.Struct)
		if !ok {
			return nil
		}
		for index := range record.NumFields() {
			if record.Field(index).Name() == field {
				return record.Field(index).Origin()
			}
		}
	}
	return nil
}

type expiryClaimConstraint struct {
	name, kind, definition string
	own, referenced        bool
	deferrable, validated  bool
	keys, referencedKeys   []string
}

type expiryClaimTrigger struct {
	catalogTrigger
	internal, builtin bool
	constraint        string
}

type expiryClaimSchema struct {
	keys, indexes, relations []string
	constraints              []expiryClaimConstraint
	triggers                 []expiryClaimTrigger
	leaf                     bool
}

func readExpiryClaimSchema(t *testing.T, inventory *ruleProjectInventory) expiryClaimSchema {
	t.Helper()
	pool := inventory.head.database.Pool
	facts := expiryClaimSchema{keys: sourcetest.PrimaryKeys(t, pool)[expiryClaimProofTable], leaf: true}
	columns := map[string]string{
		"event_id": "bigint", "role": "text", "keep_attempt": "integer", "copy_sequence": "bigint",
		"dedupe_key": "text", "kept_at": "timestamp with time zone", "dropped_at": "timestamp with time zone",
		"received_at": "timestamp with time zone", "next_attempt_at": "timestamp with time zone",
		"attempt_count": "integer", "settled_at": "timestamp with time zone", "outcome": "text",
		"rule_project": "text", "source_rule_project": "text",
	}
	for name, kind := range columns {
		if inventory.head.columns[expiryClaimProofTable][name].kind != kind {
			facts.relations = append(facts.relations, "claim column no longer has its reviewed builtin type: "+name)
		}
	}
	if len(inventory.head.columns[expiryClaimProofTable]) != len(columns) || len(inventory.head.indexes[expiryClaimProofTable]) == 0 {
		facts.relations = append(facts.relations, "claim columns/indexes have unreviewed alternatives")
	}
	for name, kind := range map[string]string{"name": "text", "holder": "uuid", "expires_at": "timestamp with time zone"} {
		if inventory.head.columns["duty_holds"][name].kind != kind {
			facts.relations = append(facts.relations, "publisher-hold column no longer has its reviewed builtin type: "+name)
		}
	}
	for table := range projectSourceColumns(t, inventory) {
		if table == expiryClaimProofTable {
			facts.leaf = false
		}
	}
	for _, trigger := range inventory.head.triggers {
		if trigger.table == expiryClaimProofTable {
			facts.triggers = append(facts.triggers, expiryClaimTrigger{catalogTrigger: trigger})
		}
	}
	rows, err := pool.Query(t.Context(), `
		select wanted.name, coalesce(c.relkind='r' and not c.relforcerowsecurity
			and pg_has_role(current_user,c.relowner,'USAGE')
			and not exists (select from pg_inherits h where h.inhrelid=c.oid or h.inhparent=c.oid)
			and not exists (select from pg_rewrite r where r.ev_class=c.oid)
			and not exists (select from pg_attribute a where a.attrelid=c.oid and a.attgenerated <> ''), false)
		from (values ('outbox_role_copy_expiries'),('duty_holds')) wanted(name)
		left join pg_class c on c.oid=to_regclass('public.' || wanted.name)`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var table string
		var safe bool
		if err := rows.Scan(&table, &safe); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if !safe {
			facts.relations = append(facts.relations, table+": not an unforced owner-run ordinary leaf relation without rules or generated columns")
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows, err = pool.Query(t.Context(), `select pg_get_indexdef(i.indexrelid)
		from pg_index i where i.indrelid='public.outbox_role_copy_expiries'::regclass order by i.indexrelid`)
	if err != nil {
		t.Fatal(err)
	}
	facts.indexes, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	rows, err = pool.Query(t.Context(), `
		select k.conname::text, k.contype::text, pg_get_constraintdef(k.oid),
			k.conrelid='public.outbox_role_copy_expiries'::regclass,
			k.confrelid='public.outbox_role_copy_expiries'::regclass, k.condeferrable, k.convalidated,
			array(select a.attname::text from unnest(k.conkey) with ordinality n(num,place)
				join pg_attribute a on a.attrelid=k.conrelid and a.attnum=n.num order by n.place),
			array(select a.attname::text from unnest(k.confkey) with ordinality n(num,place)
				join pg_attribute a on a.attrelid=k.confrelid and a.attnum=n.num order by n.place)
		from pg_constraint k where k.conrelid='public.outbox_role_copy_expiries'::regclass
			or k.confrelid='public.outbox_role_copy_expiries'::regclass order by k.oid`)
	if err != nil {
		t.Fatal(err)
	}
	facts.constraints, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (expiryClaimConstraint, error) {
		var constraint expiryClaimConstraint
		err := row.Scan(&constraint.name, &constraint.kind, &constraint.definition, &constraint.own, &constraint.referenced,
			&constraint.deferrable, &constraint.validated, &constraint.keys, &constraint.referencedKeys)
		return constraint, err
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err = pool.Query(t.Context(), `
		select t.tgname::text, p.proname::text, t.tgtype, t.tgenabled <> 'D',
			coalesce(k.conname::text,''), p.pronamespace='pg_catalog'::regnamespace
				and p.prosrc=p.proname::text and l.lanname in ('internal','c')
		from pg_trigger t join pg_proc p on p.oid=t.tgfoid join pg_language l on l.oid=p.prolang
		left join pg_constraint k on k.oid=t.tgconstraint
		where t.tgrelid='public.outbox_role_copy_expiries'::regclass and t.tgisinternal order by t.oid`)
	if err != nil {
		t.Fatal(err)
	}
	internal, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (expiryClaimTrigger, error) {
		trigger := expiryClaimTrigger{catalogTrigger: catalogTrigger{table: expiryClaimProofTable}, internal: true}
		err := row.Scan(&trigger.name, &trigger.function, &trigger.kind, &trigger.enabled, &trigger.constraint, &trigger.builtin)
		return trigger, err
	})
	if err != nil {
		t.Fatal(err)
	}
	facts.triggers = append(facts.triggers, internal...)
	return facts
}

func expiryClaimSchemaProblems(facts expiryClaimSchema) []string {
	problems := slices.Clone(facts.relations)
	if !slices.Equal(facts.keys, []string{"event_id", "role", "keep_attempt"}) {
		problems = append(problems, "selected identity no longer equals the installed full primary key")
	}
	if !facts.leaf {
		problems = append(problems, "claim table is now a lookup/P5 source")
	}
	indexes := []string{
		"create unique index outbox_role_copy_expiries_pkey on public.outbox_role_copy_expiries using btree (event_id, role, keep_attempt)",
		"create index outbox_role_copy_expiries_unsettled on public.outbox_role_copy_expiries using btree (received_at) where settled_at is null",
	}
	seenIndexes := map[int]bool{}
	for _, sql := range facts.indexes {
		tree, err := sourcetest.ParseSQL(sql)
		matched := false
		if err == nil {
			for index, contract := range indexes {
				expected, parseErr := sourcetest.ParseSQL(contract)
				if parseErr == nil && !seenIndexes[index] && lookupRepairTreesEqual(tree.ProtoReflect(), expected.ProtoReflect()) {
					seenIndexes[index], matched = true, true
				}
			}
		}
		if !matched {
			problems = append(problems, "unreviewed claim index or expression/predicate dependency: "+sql)
		}
	}
	if len(seenIndexes) != len(indexes) {
		problems = append(problems, "installed claim indexes do not match the reviewed primary and unsettled indexes")
	}
	checks := map[string]string{
		"outbox_role_copy_expiries_keep_attempt_check": "CHECK (keep_attempt >= 1)",
		"outbox_role_copy_expiries_outcome_check":      "CHECK (outcome = ANY (ARRAY['kept'::text, 'forwarded'::text, 'skipped'::text, 'carried'::text, 'undelivered'::text]))",
		"outbox_role_copy_expiries_check":              "CHECK ((settled_at IS NULL) = (outcome IS NULL))",
	}
	seenChecks := map[string]bool{}
	foreign := map[string]bool{}
	primary := 0
	for _, constraint := range facts.constraints {
		switch constraint.kind {
		case "f":
			// PostgreSQL's RI UPDATE triggers skip unchanged referencing/referenced keys.
			if constraint.own && slices.Contains(constraint.keys, "next_attempt_at") || constraint.referenced && slices.Contains(constraint.referencedKeys, "next_attempt_at") {
				problems = append(problems, constraint.name+": claim changes a foreign-key input")
			} else {
				foreign[constraint.name] = true
			}
		case "p":
			primary++
			if !constraint.own || constraint.deferrable || !constraint.validated || !slices.Equal(constraint.keys, facts.keys) {
				problems = append(problems, constraint.name+": primary-key enforcement is no longer the reviewed immediate full key")
			}
		case "n":
			if !constraint.own || constraint.deferrable || !constraint.validated || len(constraint.keys) != 1 {
				problems = append(problems, constraint.name+": unreviewed NOT NULL constraint")
			}
		case "c":
			contract, exists := checks[constraint.name]
			actual, err := sourcetest.ParseSQL("alter table public.outbox_role_copy_expiries add " + constraint.definition)
			expected, expectedErr := sourcetest.ParseSQL("alter table public.outbox_role_copy_expiries add " + contract)
			if !exists || err != nil || expectedErr != nil || !lookupRepairTreesEqual(actual.ProtoReflect(), expected.ProtoReflect()) || constraint.deferrable || !constraint.validated {
				problems = append(problems, constraint.name+": unreviewed CHECK dependency")
			} else {
				seenChecks[constraint.name] = true
			}
		default:
			problems = append(problems, constraint.name+": unreviewed claim constraint "+constraint.kind)
		}
	}
	if primary != 1 || len(seenChecks) != len(checks) {
		problems = append(problems, "installed primary/CHECK constraints are incomplete")
	}
	for _, trigger := range facts.triggers {
		if !trigger.enabled || !trigger.update() {
			continue
		}
		if trigger.internal {
			if trigger.builtin && foreign[trigger.constraint] && slices.Contains([]string{
				"RI_FKey_check_upd", "RI_FKey_noaction_upd", "RI_FKey_restrict_upd", "RI_FKey_cascade_upd", "RI_FKey_setnull_upd", "RI_FKey_setdefault_upd",
			}, trigger.function) {
				continue
			}
		} else if len(trigger.columns) != 0 && !slices.Contains(trigger.columns, "next_attempt_at") {
			continue
		}
		problems = append(problems, trigger.key()+": UPDATE can fire an unproved later locking dependency")
	}
	return slices.Compact(problems)
}
