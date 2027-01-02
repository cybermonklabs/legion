//go:build testhooks

package projects_test

import (
	"bytes"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore/prioritytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var priorityMembersKeepingFunctions = []string{
	"issues_priority_members_delete()",
	"issues_priority_members_fields()",
	"issues_priority_members_pair()",
	"issues_priority_members_rank()",
	"issues_priority_members_recompute()",
	"priority_members_event_hour()",
	"priority_members_lock()",
	"priority_members_lock_shared()",
	"priority_members_mark_exclusive()",
	"priority_members_recompute(text[],text,boolean)",
	"priority_members_row_security_stamp()",
	"priority_members_trigger_lock(text,boolean)",
	"priority_tuples_priority_members_recompute()",
}

const keepingFunctionSearchPath = "search_path=pg_catalog, public, pg_temp"

var stampPlans = []string{"plan_cache_mode=force_generic_plan", "enable_seqscan=off"}

var plpgsqlNoise = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/|'(?:[^']|'')*'`)

var keepingFunctionCall = regexp.MustCompile(`(?i)(?:^|[^\w.$])(?:public\s*\.\s*)?([a-z_][a-z0-9_$]*)\s*\(`)

var keepingFunctionWrite = regexp.MustCompile(`(?i)\b(?:insert\s+into|update|delete\s+from)\s+(?:public\s*\.\s*)?priority_members\b`)

var keepingFunctionRelation = regexp.MustCompile(`(?i)\b(?:from|join|update|into)\s+([a-z_][a-z0-9_$]*)(\s*\.)?`)

type schemaFunction struct {
	name, signature, body string
	definer               bool
	config                []string
	publicExecute         bool
}

// TestThePriorityMembersKeepingFunctionsRunAsTheirOwner reads, on a store with every migration
// applied, every trigger on public.issues, public.priority_tuples and public.priority_members, and
// the functions each trigger's function calls, followed through each body until no new one appears.
// A trigger keeps priority_members where it is on the table itself, whose rows it can change
// through new, or its function runs priority_members_mark_exclusive, or a function it reaches
// writes the table, and the functions those triggers reach are held to
// priorityMembersKeepingFunctions exactly, so a new one fails here by name. Each is held to
// security definer, to proconfig exactly keepingFunctionSearchPath, to granting EXECUTE to no
// PUBLIC, and to naming each table of the schema it reads or writes with the schema. Then it reads
// both forms of the priorities read (readPriorities) and holds that no statement either form sends,
// the two that set the full form's bounds among them, names a function of the schema that runs as its
// owner, so the read itself runs as its caller.
//
// Negative controls: 20261218171509 without the revoke of one keeping function fails naming it
// ("grants EXECUTE to PUBLIC"); one keeping function altered to security invoker there fails
// naming it ("runs as its invoker"); one keeping function set to search_path = pg_catalog, public,
// without pg_temp last, fails naming it and its setting; one unqualified issues in a body fails
// naming the function and issues.
func TestThePriorityMembersKeepingFunctionsRunAsTheirOwner(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)

	functions := map[string][]schemaFunction{}
	rows, err := database.Pool.Query(ctx, `
		select p.proname, p.oid::regprocedure::text, p.prosrc, p.prosecdef, coalesce(p.proconfig, '{}'),
		       exists (
		           select 1 from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a
		           where a.grantee = 0 and a.privilege_type = 'EXECUTE')
		from pg_proc p
		where p.pronamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatalf("read the schema's functions: %v", err)
	}
	var function schemaFunction
	if _, err := pgx.ForEachRow(rows, []any{&function.name, &function.signature, &function.body, &function.definer, &function.config, &function.publicExecute}, func() error {
		function.body = plpgsqlNoise.ReplaceAllString(function.body, " ")
		functions[function.name] = append(functions[function.name], function)
		return nil
	}); err != nil {
		t.Fatalf("read the schema's functions: %v", err)
	}
	rows, err = database.Pool.Query(ctx, `
		select relname from pg_class
		where relnamespace = 'public'::regnamespace and relkind in ('r', 'p', 'v', 'm', 'f')`)
	if err != nil {
		t.Fatalf("read the schema's tables: %v", err)
	}
	tableNames, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the schema's tables: %v", err)
	}
	rows, err = database.Pool.Query(ctx, `
		select t.tgname, c.relname, p.proname
		from pg_trigger t
		join pg_class c on c.oid = t.tgrelid
		join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal and t.tgrelid in ('public.issues'::regclass, 'public.priority_tuples'::regclass, 'public.priority_members'::regclass)
		order by c.relname, t.tgname`)
	if err != nil {
		t.Fatalf("read the triggers on issues, priority_tuples and priority_members: %v", err)
	}
	type trigger struct{ name, table, function string }
	var tgName, tgTable, tgFunction string
	var triggers []trigger
	if _, err := pgx.ForEachRow(rows, []any{&tgName, &tgTable, &tgFunction}, func() error {
		triggers = append(triggers, trigger{tgName, tgTable, tgFunction})
		return nil
	}); err != nil {
		t.Fatalf("read the triggers on issues, priority_tuples and priority_members: %v", err)
	}

	reached := func(name string) []string {
		seen := map[string]bool{name: true}
		for next := []string{name}; len(next) > 0; {
			current := next[0]
			next = next[1:]
			for _, f := range functions[current] {
				for _, call := range keepingFunctionCall.FindAllStringSubmatch(f.body, -1) {
					callee := strings.ToLower(call[1])
					if _, schema := functions[callee]; schema && !seen[callee] {
						seen[callee] = true
						next = append(next, callee)
					}
				}
			}
		}
		return slices.Sorted(maps.Keys(seen))
	}
	keeping := map[string]bool{}
	var keepers []string
	for _, tg := range triggers {
		closure := reached(tg.function)
		keeps := tg.table == "priority_members" || tg.function == "priority_members_mark_exclusive" || slices.ContainsFunc(closure, func(name string) bool {
			return slices.ContainsFunc(functions[name], func(f schemaFunction) bool { return keepingFunctionWrite.MatchString(f.body) })
		})
		if !keeps {
			continue
		}
		keepers = append(keepers, tg.table+"."+tg.name)
		for _, name := range closure {
			keeping[name] = true
		}
	}
	t.Logf("the triggers that keep priority_members: %v", keepers)
	var found []string
	for name := range keeping {
		for _, f := range functions[name] {
			found = append(found, f.signature)
		}
	}
	slices.Sort(found)
	if !slices.Equal(found, priorityMembersKeepingFunctions) {
		t.Errorf("the functions that keep priority_members are %v, want %v: a function missing from the list keeps the table without its review, and one listed and not found no longer keeps it",
			found, priorityMembersKeepingFunctions)
	}
	tables := map[string]bool{}
	for _, table := range tableNames {
		tables[table] = true
	}
	for _, name := range slices.Sorted(maps.Keys(keeping)) {
		for _, f := range functions[name] {
			if !f.definer {
				t.Errorf("%s runs as its invoker, want security definer: a writer's row security would hide issues from it", f.signature)
			}
			if config := slices.DeleteFunc(slices.Clone(f.config), func(setting string) bool { return slices.Contains(stampPlans, setting) }); !slices.Equal(config, []string{keepingFunctionSearchPath}) {
				t.Errorf("%s sets %q, want [%s], and at most %s beside it", f.signature, f.config, keepingFunctionSearchPath, stampPlans)
			}
			if f.publicExecute {
				t.Errorf("%s grants EXECUTE to PUBLIC, want it revoked: any role could call it with its owner's rights", f.signature)
			}
			for _, relation := range keepingFunctionRelation.FindAllStringSubmatch(f.body, -1) {
				if relation[2] == "" && tables[strings.ToLower(relation[1])] {
					t.Errorf("%s names the table %s without its schema: %q", f.signature, relation[1], strings.TrimSpace(relation[0]))
				}
			}
		}
	}

	type ownerRun struct {
		signature string
		named     *regexp.Regexp
	}
	var ownerRuns []ownerRun
	for name, overloads := range functions {
		for _, f := range overloads {
			if f.definer {
				ownerRuns = append(ownerRuns, ownerRun{f.signature, regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(name) + `\b`)})
			}
		}
	}
	counter := &apitest.StatementCounter{}
	server := testserver.DirectServer(core.Deps{Store: storetest.TracedStore(t, database, counter)})
	for _, form := range []struct {
		name    string
		summary bool
		ends    []string
	}{
		{"full", false, []string{store.ReadOnlyConfig, store.StatementTimeoutConfig(issues.PriorityReadStatementTimeoutForTest), issues.PriorityReadQueryForTest}},
		{"summary", true, []string{issues.PrioritySummaryQueryForTest}},
	} {
		since := counter.Mark()
		if _, _, err := api.ServerReadPrioritiesForTest(server, ctx, nil, []string{}, form.summary); err != nil {
			t.Fatalf("read the %s priorities: %v", form.name, err)
		}
		counter.Mu.Lock()
		sent := slices.Clone(counter.Sent[since:])
		counter.Mu.Unlock()
		if last := sent[max(len(sent)-len(form.ends), 0):]; !slices.EqualFunc(last, form.ends, func(s apitest.SentStatement, want string) bool { return s.Sql == want }) {
			t.Fatalf("the %s priorities read ends with %v, want its settings and its statement over the stored membership: %q", form.name, last, form.ends)
		}
		for i, statement := range sent {
			for _, run := range ownerRuns {
				if run.named.MatchString(statement.Sql) {
					t.Errorf("statement %d of the %s priorities read names %s, which runs as its owner", i+1, form.name, run.signature)
				}
			}
		}
	}
}

// TestThePriorityMembersCarryTheirMemberIssuesProject writes, through the routes, projects OPEN and
// HUSH and three chains of one priority across them: (a) an issue of HUSH that states the priority
// over an issue of OPEN, (b) an issue of OPEN that states it over an issue of HUSH, and (c) an
// issue of OPEN that states it over an issue of HUSH over an issue of OPEN. The triggers write
// every row. Before and after each write kind - a parent cleared, a parent set, a parent moved, a
// status, a close, the priority stated on the middle issue of (c) and retracted there - each row of
// priority_members carries its member issue's project, the one a separate read of issues gives; the
// issue of OPEN in (a) has its row of the priority wherever it has its parent, so a row-security
// policy that reads each row's project counts it under the priority for a reader of OPEN; every row
// equals what prioritytest computes in Go from the base tables; and
// graphcensus.CensusPriorityMembers reads no difference.
//
// Negative control: priority_members_recompute writing each row with the project of the nearest
// issue that states the priority instead of the member issue's fails at parent-set, at chain (a),
// whose top issue is of HUSH: prioritytest.CheckStoredMembers names the row of OPEN-1 that stores
// `project=HUSH`, and the census reads `fields_differing=1`. The fixture passes it, since the status
// move of each of its issues writes that issue's own project onto its rows
// (issues_priority_members_fields).
func TestThePriorityMembersCarryTheirMemberIssuesProject(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "OPEN", "HUSH")
	const priority = "compiler"
	apitest.CreateTestPriority(t, handler, map[string]any{"id": priority, "title": "Compiler"}, "alice")
	states := []string{priority}

	hushRoot := apitest.SeedPriorityIssue(t, handler, "HUSH", "Hidden issue that states the priority", "todo", "", states)
	openLeaf := apitest.SeedPriorityIssue(t, handler, "OPEN", "Visible child of the hidden issue", "todo", hushRoot, nil)
	deepRoot := apitest.SeedPriorityIssue(t, handler, "OPEN", "Visible issue that states the priority two levels up", "todo", "", states)
	hushMiddle := apitest.SeedPriorityIssue(t, handler, "HUSH", "Hidden middle issue", "todo", deepRoot, nil)
	deepLeaf := apitest.SeedPriorityIssue(t, handler, "OPEN", "Visible leaf below the hidden middle issue", "todo", hushMiddle, nil)
	openRoot := apitest.SeedPriorityIssue(t, handler, "OPEN", "Visible issue that states the priority above a hidden child", "todo", "", states)
	hushLeaf := apitest.SeedPriorityIssue(t, handler, "HUSH", "Hidden child of the visible issue", "todo", openRoot, nil)

	requireOpenLeafCounted := func(t *testing.T, counted bool) {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*) from public.priority_members where issue_key = $1 and priority_id = $2`, openLeaf, priority).Scan(&rows); err != nil {
			t.Fatalf("count the rows of %s: %v", openLeaf, err)
		}
		switch {
		case counted && rows != 1:
			t.Fatalf("chain (a): %s, the issue of OPEN under the issue of HUSH that states %s, has %d rows of it, want 1: a reader of OPEN would count it under no priority",
				openLeaf, priority, rows)
		case !counted && rows != 0:
			t.Fatalf("%s has %d rows of %s with no parent, want none", openLeaf, rows, priority)
		}
	}
	check := func(t *testing.T, openLeafCounted bool) {
		t.Helper()
		requireOpenLeafCounted(t, openLeafCounted)
		prioritytest.CheckStoredMembers(t, database.Pool)
		report, err := graphcensus.CensusPriorityMembers(t.Context(), database.Pool)
		if err != nil {
			t.Fatalf("take the census of priority_members: %v", err)
		}
		if !report.Equal() {
			var lines bytes.Buffer
			report.Write(&lines)
			t.Errorf("the census of priority_members reads a difference:\n%s", lines.String())
		}
	}
	if !t.Run("fixture", func(t *testing.T) { check(t, true) }) {
		return
	}

	patch := func(t *testing.T, key, field string, value any) {
		t.Helper()
		mustPriorityWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{field: value}, http.StatusOK)
	}
	for _, step := range []struct {
		name            string
		write           func(*testing.T)
		openLeafCounted bool
	}{
		{"parent-cleared", func(t *testing.T) { patch(t, openLeaf, "parent", nil) }, false},
		{"parent-set", func(t *testing.T) { patch(t, openLeaf, "parent", hushRoot) }, true},
		{"parent-moved", func(t *testing.T) { patch(t, hushLeaf, "parent", hushMiddle) }, true},
		{"status", func(t *testing.T) { apitest.MoveTestIssue(t, handler, deepLeaf, "in_progress", "alice") }, true},
		{"close", func(t *testing.T) { apitest.MoveTestIssue(t, handler, deepLeaf, "done", "alice") }, true},
		{"advance", func(t *testing.T) { patch(t, hushMiddle, "advances", states) }, true},
		{"retract", func(t *testing.T) { patch(t, hushMiddle, "advances", []string{}) }, true},
	} {
		if !t.Run(step.name, func(t *testing.T) {
			step.write(t)
			check(t, step.openLeafCounted)
		}) {
			break
		}
	}
}
