package storetest

import (
	"context"
	"strings"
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
	return beside(t, database, store.OpenRequestPoolForTest, atEnd)
}

// AskAsStepTwo has the requests of a build of step 1 ask database for their role as a build of step 2, which works as
// store.OpenRole while nothing can be hidden and not as the tables' owner. The function that the migrations made goes on
// under the name dispatch_role_for_step. Where applications are named, only their connections ask so. Only the statement that
// takes a role for a request asks as step 2: any other question, such as store.MayHideSQL, keeps the answer for step 1, as it
// does beside a build of step 2.
func AskAsStepTwo(t testing.TB, database *store.Store, applications ...string) {
	t.Helper()
	asks := "build_step = 1 and position('dispatch.request_role' in current_query()) > 0"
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

// RequestAsOwner carries request viewer settings on owner-authorized connections for differential tests.
func RequestAsOwner(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	return beside(t, database, store.OpenRequestPoolAsOwnerForTest, func(step func()) { testcleanup.Add(t, step) })
}

func beside(t testing.TB, database *store.Store, open func(context.Context, *store.Pool) (*store.Pool, error), atEnd func(func())) *store.Store {
	t.Helper()
	pool, err := open(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("storetest: open request pool: %v", err)
	}
	atEnd(func() { closeAtTheSharedWait(t, "the request pool beside the test's database", pool) })
	return database.RequestStore(pool)
}
