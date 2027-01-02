package storetest

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// Request opens a request store beside the isolated system store and closes it after the test. It turns row security
// on, so the policies judge what a test reads and writes there while nothing is private too.
func Request(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	TurnRowSecurityOn(t, database)
	return RequestAsReleased(t, database)
}

// RequestAsReleased is Request with row security left as it stands: off, in a database that no test has changed.
func RequestAsReleased(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	return RequestClosedBy(t, database, func(step func()) { testcleanup.Add(t, step) })
}

// RequestClosedBy closes the request pool through atEnd before a server destroys its database.
func RequestClosedBy(t testing.TB, database *store.Store, atEnd func(func())) *store.Store {
	t.Helper()
	AskAsStepTwo(t, database)
	return beside(t, database, store.OpenRequestPool, atEnd)
}

var openedToRequests sync.Map

// OpenToRequests gives the roles of a request their rights on tables that their class closes, for a test of a step whose
// route does not run as such a role yet. The change that moves the route gives it another way and takes the call out. The request
// index check of the test's process opens the same tables before it asks for a plan.
func OpenToRequests(t testing.TB, database *store.Store, tables ...string) {
	t.Helper()
	for _, table := range tables {
		if class := store.RowSecurityClasses[table]; class.Closed == "" && class.Class != store.RowSecurityServer {
			t.Fatalf("the class of %s does not close it: take it out of this call", table)
		}
		changeState(t, database, "grant select, insert, update, delete on public."+table+" to "+store.RequestRole+", "+store.OpenRole)
		openedToRequests.Store(table, true)
	}
}

// OpenTaskTables is OpenToRequests for the closed tables that the routes of an issue's tasks, of its checks and of its close use.
func OpenTaskTables(t testing.TB, database *store.Store) {
	t.Helper()
	OpenToRequests(t, database, "branch_commits", "check_state_pull_scope_owed", "check_states_owed", "commit_pull_reads",
		"event_recipients", "issue_close_requests", "issue_continuation_keys", "issue_continuations", "project_repository_ids",
		"pull_request_former_heads", "repository_default_branches")
	for table, class := range store.RowSecurityClasses {
		if class.Closed != "" && (strings.HasPrefix(table, "workflow_") || strings.HasPrefix(table, "ci_")) {
			OpenToRequests(t, database, table)
		}
	}
}

// AskAsStepTwo has the requests of a build of step 1 ask database for their role as a build of step 2, which works as
// store.OpenRole while row security is off and nobody is limited, and not as the tables' owner. The function that the
// migrations made goes on under the name dispatch_role_for_step. Where applications are named, only their connections ask so.
func AskAsStepTwo(t testing.TB, database *store.Store, applications ...string) {
	t.Helper()
	asks := "build_step = 1"
	if len(applications) != 0 {
		asks += " and split_part(current_setting('application_name'), '/', 1) in ('" + strings.Join(applications, "', '") + "')"
	}
	changeState(t, database, `do $ask$ begin
		perform pg_advisory_xact_lock(hashtext('dispatch_role_for_step'));
		if to_regprocedure('public.dispatch_role_for_build(integer)') is null or to_regprocedure('public.dispatch_role_for_step(integer)') is not null then
			return;
		end if;
		alter function public.dispatch_role_for_build(integer) rename to dispatch_role_for_step;
		create function public.dispatch_role_for_build(build_step integer) returns text
		language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
		as $$ select public.dispatch_role_for_step(case when `+asks+` then 2 else build_step end) $$;
		revoke all on function public.dispatch_role_for_build(integer) from public;
		grant execute on function public.dispatch_role_for_build(integer) to dispatch_app;
		if to_regrole('dispatch_open') is not null and has_function_privilege('dispatch_open', 'public.dispatch_role_for_step(integer)', 'execute') then
			grant execute on function public.dispatch_role_for_build(integer) to dispatch_open;
		end if;
	end $ask$`)
}

func beside(t testing.TB, database *store.Store, open func(context.Context, *store.Pool, int) (*store.Pool, error), atEnd func(func())) *store.Store {
	t.Helper()
	request, _ := database.Pool.SharedParts()
	pool, err := open(context.Background(), database.Pool, min(request, int(database.Pool.Config().MaxConns)))
	if err != nil {
		t.Fatalf("storetest: open request pool: %v", err)
	}
	atEnd(func() { closeAtTheSharedWait(t, "the request pool beside the test's database", pool) })
	return database.RequestStore(pool)
}
