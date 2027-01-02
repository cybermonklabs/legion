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

const ownerWithTheKeptCounts = "migration 20261225210000_kept_count_request_reader makes it run as its owner and has every stored count made anew once, " +
	"and no project can be private before that"

// callersTriggers holds the reason of each trigger function that touches a table with row security, or
// one that a request may not read, and yet runs with the rights of the request whose write fires it.
var callersTriggers = map[string]string{
	"artifact_versions_authors_shape": "it reads no row: it names artifact_versions in the text of its error alone",
	"issue_role_holders_revise":       "it writes one row alone, the count of the saved row's issue, whose policy asks for the same project",
	"legion_fence_activation": "only a server's registration writes server_processes, as the tables' owner. As its owner it could tell " +
		"a request of a hidden project's fence in the text of its error",
	"record_launch_team_lifecycle": ownerWithTheTaskTables,
	"asks_normalize_approved_carries_version": "it copies a value of a review into the saved question, which names the document itself: " +
		"as its owner it could show the writer a value of a hidden document. This build writes the value with the question, " +
		"so the trigger reads a review only for a row of an earlier build, which writes as the tables' owner",
	"backlink_mark_ask_block_refs":     ownerWithTheKeptCounts,
	"backlink_mark_ask_blocks":         ownerWithTheKeptCounts,
	"backlink_mark_block_refs":         ownerWithTheKeptCounts,
	"backlink_mark_comment_block_refs": ownerWithTheKeptCounts,
	"backlink_mark_graph_tuples":       ownerWithTheKeptCounts,
	"backlink_mark_message_block_refs": ownerWithTheKeptCounts,
	"backlink_mark_refs":               ownerWithTheKeptCounts,
	"search_text_versions_inserted": "only the fill of the keyword index inserts into search_text_versions, as the tables' owner. " +
		"Once a request writes there, it runs as its owner, since it ends the item's earlier versions",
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
			faults = append(faults, "callersTriggers names "+function+", which no request's write fires with the caller's rights on a table with row security or one that a request may not read: take the entry out")
		}
	}
	return faults
}

func callersTriggersOf(t *testing.T, tx pgx.Tx) map[string][]string {
	t.Helper()
	var functions, guarded []string
	if err := tx.QueryRow(t.Context(), `select
		array(select distinct p.proname::text from pg_trigger t join pg_proc p on p.oid = t.tgfoid
			where p.pronamespace = 'public'::regnamespace and not p.prosecdef and not t.tgisinternal
				and (t.tgtype & 4 <> 0 and has_any_column_privilege($1::name, t.tgrelid, 'INSERT')
					or t.tgtype & 8 <> 0 and has_table_privilege($1::name, t.tgrelid, 'DELETE')
					or t.tgtype & 16 <> 0 and has_any_column_privilege($1::name, t.tgrelid, 'UPDATE')
					or t.tgtype & 32 <> 0 and has_table_privilege($1::name, t.tgrelid, 'TRUNCATE'))),
		array(select relname::text from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p')
			and (relrowsecurity or not has_any_column_privilege($1::name, oid, 'SELECT')))`,
		store.RequestRole).Scan(&functions, &guarded); err != nil {
		t.Fatalf("read the trigger functions and the tables that are not open to a request: %v", err)
	}
	bodies, err := readBodies(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string][]string{}
	for _, function := range functions {
		if tables := tablesWithCallersRights(bodies, guarded, function); len(tables) > 0 {
			found[function] = tables
		}
	}
	return found
}

// tablesWithCallersRights gives the tables of guarded that function names, or that a function or a
// view below it names. It stops at a function that runs as its owner, which no policy judges.
func tablesWithCallersRights(bodies map[string]catalogBody, guarded []string, function string) []string {
	seen, reached := map[string]bool{function: true}, map[string]bool{}
	for pending := []string{function}; len(pending) > 0; pending = pending[1:] {
		body := bodies[pending[0]]
		names := body.namesWithoutLiterals()
		if dynamicSQL.MatchString(body.Text) {
			names = bodyWord.FindAllString(body.Text, -1)
		}
		for _, name := range names {
			if slices.Contains(guarded, name) {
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
// the writer sees. On a table that a request may not read, they refuse the request's write.
func TestATriggerThatTouchesATableWithRowSecurityRunsAsItsOwner(t *testing.T) {
	t.Parallel()
	tx, err := Open(t).Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()

	for _, fault := range callersTriggerFaults(callersTriggersOf(t, tx)) {
		t.Error(fault)
	}

	if _, err := tx.Exec(t.Context(), `
		create function probe_counts_comments() returns bigint language sql stable as 'select count(*) from comments';
		create function probe_derives() returns trigger language plpgsql as $$ begin perform probe_counts_comments(); return null; end $$;
		create trigger probe_derives after insert on issues for each row execute function probe_derives();
		create table probe_closed (id int);
		revoke all on probe_closed from dispatch_app;
		create function probe_reads_closed() returns trigger language plpgsql as $$ begin perform from probe_closed; return null; end $$;
		create trigger probe_reads_closed after insert on issues for each row execute function probe_reads_closed()`); err != nil {
		t.Fatal(err)
	}
	found := callersTriggersOf(t, tx)
	if got := found["probe_reads_closed"]; !slices.Equal(got, []string{"probe_closed"}) {
		t.Errorf("a new trigger that reads a table closed to requests is found with %q, want probe_closed", got)
	}
	if got := found["probe_derives"]; !slices.Equal(got, []string{"comments"}) {
		t.Errorf("a new trigger that reads comments through a function is found with %q, want comments", got)
	}
	requireCallersTriggerFault(t, found, "probe_derives")

	if _, err := tx.Exec(t.Context(), `alter function probe_derives() security definer; alter function role_holders_mirror() security definer`); err != nil {
		t.Fatal(err)
	}
	found = callersTriggersOf(t, tx)
	if got := found["probe_derives"]; got != nil {
		t.Errorf("the same trigger as its owner is found with %q, want nothing", got)
	}
	requireCallersTriggerFault(t, found, "role_holders_mirror")
}

func requireCallersTriggerFault(t *testing.T, found map[string][]string, function string) {
	t.Helper()
	if faults := callersTriggerFaults(found); !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, function) }) {
		t.Errorf("the check does not refuse %s: %q", function, faults)
	}
}
