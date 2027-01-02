package storetest

import (
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//go:embed testdata/unsafe-on-main-signatures.txt
var unsafeOnMain string

const asOnMain = "as on `main`"

var unsafeWithReason = map[string]string{
	"dispatch_session_visible(text)":         "every statement that lists a session calls it, and no such statement has a parallel plan on `main`, whose session_clause_visible is not parallel safe",
	"dispatch_session_content_visible(text)": "as dispatch_session_visible, in the place of `main`'s session_content_visible",
	"dispatch_role_held_hidden(text,jsonb)":  "it calls session_clause_visible(text,jsonb,boolean), which is not parallel safe",
	"session_addressed_visible(text,jsonb)":  "it calls session_clause_visible(text,jsonb,boolean), which is not parallel safe",
	"dispatch_session_hidden(text,jsonb)":    "it calls session_clause_visible(text,jsonb,boolean), which is not parallel safe",
	"dispatch_search_items(text,text,tsquery,text[],text[],text,text,timestamp with time zone,timestamp with time zone,text,integer,tid[],text[],jsonb)": "" +
		"it executes SQL that it builds, with title checks and BM25 scoring that are not parallel safe",
	"document_version_words(text)":                                                          "it calls search_vector(text,text), which is not parallel safe",
	"document_version_words_may_wait()":                                                     "only the background step of the search words asks it, once in a read of one row",
	"dispatch_lock_going_inputs(uuid,text[],text[],uuid[],uuid[])":                          "it takes ordered key share locks and advisory locks",
	"search_texts_copied(text,text,timestamp with time zone,text,vector,bigint)":            "its own statement runs with parallel workers, which PostgreSQL starts for no statement inside a worker",
	"merge_bot_record_first_readiness(text,uuid,uuid,timestamp with time zone,jsonb,jsonb)": "it inserts and updates rows of merge_bot_first_readiness",
	"merge_bot_repair_first_readiness(text,uuid[])":                                         "it updates and deletes rows of merge_bot_first_readiness",
	"embeddings_store(text[],text[],text[],text)":                                           "it inserts and updates rows of embeddings",
	"meaning_vectors_owner_copy(text,text,text)":                                            "it inserts and updates rows of meaning_vectors",
	"meaning_vectors_owner_differing(text,text,text[])":                                     "it calls meaning_vectors_owner(text,text), which is not parallel safe",
}

func unsafeReasons(t *testing.T) map[string]string {
	t.Helper()
	reasons := maps.Clone(unsafeWithReason)
	for signature := range strings.Lines(unsafeOnMain) {
		signature = strings.TrimSpace(signature)
		if reasons[signature] != "" {
			t.Errorf("the lists name %s twice", signature)
		}
		reasons[signature] = asOnMain
	}
	for signature, reason := range reasons {
		if signature == "" || reason == "" {
			t.Errorf("the lists name %q with the reason %q, want both", signature, reason)
		}
	}
	return reasons
}

type parallelFunction struct {
	Signature                  string
	Safe, InPolicy, Executable bool
}

func parallelFunctions(t *testing.T, q store.Queryer) []parallelFunction {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		select p.oid::regprocedure::text, p.proparallel = 's',
			exists (select from pg_depend d join pg_policy pol on d.classid = 'pg_policy'::regclass and d.objid = pol.oid
				where d.refclassid = 'pg_proc'::regclass and d.refobjid = p.oid),
			has_function_privilege($1::name, p.oid, 'execute')
		from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prorettype <> 'trigger'::regtype
			and not exists (select from pg_depend e where e.classid = 'pg_proc'::regclass and e.objid = p.oid and e.deptype = 'e')`, store.RequestRole)
	if err != nil {
		t.Fatalf("read the functions: %v", err)
	}
	functions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[parallelFunction])
	if err != nil {
		t.Fatalf("read the functions: %v", err)
	}
	return functions
}

func unsafeInPolicies(functions []parallelFunction) []string {
	var unsafe []string
	for _, function := range functions {
		if function.InPolicy && !function.Safe {
			unsafe = append(unsafe, function.Signature)
		}
	}
	slices.Sort(unsafe)
	return unsafe
}

func undecided(functions []parallelFunction, reasons map[string]string) []string {
	var unsafe []string
	for _, function := range functions {
		if function.Executable && !function.Safe && reasons[function.Signature] == "" {
			unsafe = append(unsafe, function.Signature)
		}
	}
	slices.Sort(unsafe)
	return unsafe
}

func TestTheParallelCheckHoldsEachFunctionOfAPolicyToSafe(t *testing.T) {
	t.Parallel()
	functions := parallelFunctions(t, Open(t).Pool)

	if !slices.ContainsFunc(functions, func(f parallelFunction) bool { return f.InPolicy }) {
		t.Fatal("no policy names a function, so this test proves nothing")
	}
	if unsafe := unsafeInPolicies(functions); len(unsafe) > 0 {
		t.Errorf("policies name functions that are not parallel safe, and each ends every parallel plan of its table's statements: %s", strings.Join(unsafe, ", "))
	}
}

func TestTheParallelCheckHoldsEachUnsafeFunctionToItsListedReason(t *testing.T) {
	t.Parallel()
	reasons := unsafeReasons(t)
	functions := parallelFunctions(t, Open(t).Pool)

	if unsafe := undecided(functions, reasons); len(unsafe) > 0 {
		t.Errorf("%s may execute functions that are not parallel safe and that no list gives a reason for: %s", store.RequestRole, strings.Join(unsafe, ", "))
	}
	for _, signature := range slices.Sorted(maps.Keys(reasons)) {
		if !slices.ContainsFunc(functions, func(f parallelFunction) bool { return f.Signature == signature && f.Executable && !f.Safe }) {
			t.Logf("the lists name %s, which this database lacks or holds safe", signature)
		}
	}
}

func TestTheParallelCheckFindsANewFunctionAndANewOverload(t *testing.T) {
	t.Parallel()
	database := Open(t)
	reasons := unsafeReasons(t)
	before := parallelFunctions(t, database.Pool)
	if _, err := database.Pool.Exec(t.Context(), `
		create function probe_unsafe() returns boolean language sql stable as 'select true';
		create function probe_restricted() returns boolean language sql stable parallel restricted as 'select true';
		create function probe_safe() returns boolean language sql stable parallel safe as 'select true';
		create function probe_withheld() returns boolean language sql stable as 'select true';
		revoke execute on function probe_withheld() from public;
		create function merge_window_issue_pulls(integer) returns boolean language sql stable as 'select true';
		create table probe_policy (id integer primary key);
		alter table probe_policy enable row level security;
		create policy probe on probe_policy to dispatch_app using (probe_safe() and probe_unsafe() and session_clause_visible('s', '{}'::jsonb, true))`); err != nil {
		t.Fatalf("make the functions and the policy: %v", err)
	}

	after := parallelFunctions(t, database.Pool)

	added := func(before, after []string) string {
		return fmt.Sprint(slices.DeleteFunc(slices.Clone(after), func(signature string) bool { return slices.Contains(before, signature) }))
	}
	if got, want := added(undecided(before, reasons), undecided(after, reasons)), "[merge_window_issue_pulls(integer) probe_restricted() probe_unsafe()]"; got != want {
		t.Errorf("the check adds %s to the functions without a reason, want %s", got, want)
	}
	if got, want := added(unsafeInPolicies(before), unsafeInPolicies(after)), "[probe_unsafe() session_clause_visible(text,jsonb,boolean)]"; got != want {
		t.Errorf("the check adds %s to the unsafe functions of a policy, want %s: a listed reason excuses no policy", got, want)
	}
}
