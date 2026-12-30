package storetest

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The switch refuses while a table of the tasks is open to requests (tablesLeftOpen in store).
const ownerWithTheTaskTables = "the change that decides whose rows the tables of the tasks hold makes it run as its owner, and no project can be private before that"

const ownerWithTheSearchUpkeep = "the change that closes the tables of the search's upkeep makes it run as its owner. " +
	"Until then those tables stand open to requests, and no project can be private while they do"

// callersTriggers holds the reason of each trigger function that touches a table with row security
// and yet runs with the rights of the request whose write fires it.
var callersTriggers = map[string]string{
	"artifact_versions_authors_shape": "it reads no row: it names artifact_versions in the text of its error alone",
	"issue_role_holders_revise":       "it writes one row alone, the count of the saved row's issue, whose policy asks for the same project",
	"legion_fence_activation": "only a server's registration writes server_processes, as the tables' owner. As its owner it could tell " +
		"a request of a hidden project's fence in the text of its error",
	"owe_workflow_task_readiness_trunk": ownerWithTheTaskTables,
	"owe_workflow_task_readiness_write": ownerWithTheTaskTables,
	"record_launch_team_lifecycle":      ownerWithTheTaskTables,
	"asks_normalize_approved_carries_version": "it copies a value of a review into the saved question, which names the document itself: " +
		"as its owner it could show the writer a value of a hidden document. This build writes the value with the question, " +
		"so the trigger reads a review only for a row of an earlier build, which writes as the tables' owner",
	"search_upkeep_artifact_versions_mark": ownerWithTheSearchUpkeep,
	"search_upkeep_artifacts_mark":         ownerWithTheSearchUpkeep,
	"search_upkeep_embedding_rows":         ownerWithTheSearchUpkeep,
	"search_upkeep_issues_mark":            ownerWithTheSearchUpkeep,
	"role_holders_mirror": "it reads no other row, and writes the saved row's holder into a table that has the same policy; " +
		"a write of this build turns it off and fills both tables itself",
}

// callersTriggerFaults names each trigger function of found that has no reason, and each reason
// whose function is not among found.
func callersTriggerFaults(found map[string][]string) []string {
	var faults []string
	for _, function := range slices.Sorted(maps.Keys(found)) {
		if callersTriggers[function] == "" {
			faults = append(faults, "a request's write fires "+function+" with the caller's rights, and it touches "+strings.Join(found[function], ", ")+
				": run it as its owner, as migration 20261229080236_derived_row_trigger_owners does for others, or give callersTriggers the reason")
		}
	}
	for _, function := range slices.Sorted(maps.Keys(callersTriggers)) {
		if len(found[function]) == 0 {
			faults = append(faults, "callersTriggers names "+function+", which no request's write fires with the caller's rights on a table with row security: take the entry out")
		}
	}
	return faults
}

const (
	policedTables     = `select relname::text from pg_class where relnamespace = 'public'::regnamespace and relrowsecurity`
	withheldFunctions = `select proname::text from pg_proc where pronamespace = 'public'::regnamespace
		and prorettype <> 'trigger'::regtype and not has_function_privilege($1::name, oid, 'EXECUTE')`
)

// callersTriggersOf gives, for each trigger function that a request's write fires with the caller's
// rights, the names of the query sought that it reaches (namedWithCallersRights).
func callersTriggersOf(t *testing.T, tx pgx.Tx, sought string) map[string][]string {
	t.Helper()
	var functions, names []string
	if err := tx.QueryRow(t.Context(), `select
		array(select distinct p.proname::text from pg_trigger t join pg_proc p on p.oid = t.tgfoid
			where p.pronamespace = 'public'::regnamespace and not p.prosecdef and not t.tgisinternal
				and (t.tgtype & 4 <> 0 and has_any_column_privilege($1::name, t.tgrelid, 'INSERT')
					or t.tgtype & 8 <> 0 and has_table_privilege($1::name, t.tgrelid, 'DELETE')
					or t.tgtype & 16 <> 0 and has_any_column_privilege($1::name, t.tgrelid, 'UPDATE')
					or t.tgtype & 32 <> 0 and has_table_privilege($1::name, t.tgrelid, 'TRUNCATE'))),
		array(`+sought+`)`,
		store.RequestRole).Scan(&functions, &names); err != nil {
		t.Fatalf("read the trigger functions and the names they are searched for: %v", err)
	}
	bodies, err := readBodies(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string][]string{}
	for _, function := range functions {
		if reached := namedWithCallersRights(bodies, names, function); len(reached) > 0 {
			found[function] = reached
		}
	}
	return found
}

// namedWithCallersRights gives the names of sought that function names, or that a function or a
// view below it names. It stops at a function that runs as its owner, which no policy judges.
func namedWithCallersRights(bodies map[string]catalogBody, sought []string, function string) []string {
	seen, reached := map[string]bool{function: true}, map[string]bool{}
	for pending := []string{function}; len(pending) > 0; pending = pending[1:] {
		body := bodies[pending[0]]
		names := body.namesWithoutLiterals()
		if dynamicSQL.MatchString(body.Text) {
			names = bodyWord.FindAllString(body.Text, -1)
		}
		for _, name := range names {
			if slices.Contains(sought, name) {
				reached[name] = true
			}
			if below, known := bodies[name]; known && !below.OwnerRun && !seen[name] {
				seen[name] = true
				pending = append(pending, name)
			}
		}
	}
	return slices.Sorted(maps.Keys(reached))
}

// TestATriggerThatTouchesATableWithRowSecurityRunsAsItsOwner: with the caller's rights, the rows
// that a trigger derives lack what the writer cannot see, and each of its statements asks again what
// the writer sees.
func TestATriggerThatTouchesATableWithRowSecurityRunsAsItsOwner(t *testing.T) {
	t.Parallel()
	tx, err := Open(t).Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()

	for _, fault := range callersTriggerFaults(callersTriggersOf(t, tx, policedTables)) {
		t.Error(fault)
	}

	if _, err := tx.Exec(t.Context(), `
		create function probe_counts_comments() returns bigint language sql stable as 'select count(*) from comments';
		create function probe_derives() returns trigger language plpgsql as $$ begin perform probe_counts_comments(); return null; end $$;
		create trigger probe_derives after insert on issues for each row execute function probe_derives()`); err != nil {
		t.Fatal(err)
	}
	found := callersTriggersOf(t, tx, policedTables)
	if got := found["probe_derives"]; !slices.Equal(got, []string{"comments"}) {
		t.Errorf("a new trigger that reads comments through a function is found with %q, want comments", got)
	}
	requireCallersTriggerFault(t, found, "probe_derives")

	if _, err := tx.Exec(t.Context(), `alter function probe_derives() security definer; alter function role_holders_mirror() security definer`); err != nil {
		t.Fatal(err)
	}
	found = callersTriggersOf(t, tx, policedTables)
	if got := found["probe_derives"]; got != nil {
		t.Errorf("the same trigger as its owner is found with %q, want nothing", got)
	}
	requireCallersTriggerFault(t, found, "role_holders_mirror")
}

// TestATriggerThatARequestFiresCallsNoFunctionWithheldFromIt: such a call ends the request's write
// with an error, although the request may write the table.
func TestATriggerThatARequestFiresCallsNoFunctionWithheldFromIt(t *testing.T) {
	t.Parallel()
	tx, err := Open(t).Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()

	found := callersTriggersOf(t, tx, withheldFunctions)
	for _, function := range slices.Sorted(maps.Keys(found)) {
		t.Errorf("a request's write fires %s with the caller's rights, and it calls %s, which a request may not run: run it as its owner, as migration 20261228140000_pull_request_follow_up_owners does for others",
			function, strings.Join(found[function], ", "))
	}

	if _, err := tx.Exec(t.Context(), `alter function check_states_owe_former_head() security invoker`); err != nil {
		t.Fatal(err)
	}
	if got := callersTriggersOf(t, tx, withheldFunctions)["check_states_owe_former_head"]; !slices.Equal(got, []string{"check_states_owe_pull_request"}) {
		t.Errorf("a trigger with the caller's rights that calls check_states_owe_pull_request is found with %q", got)
	}
}

func requireCallersTriggerFault(t *testing.T, found map[string][]string, function string) {
	t.Helper()
	if faults := callersTriggerFaults(found); !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, function) }) {
		t.Errorf("the check does not refuse %s: %q", function, faults)
	}
}
