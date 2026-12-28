package store

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheReleaseWaitsForEachTransactionThatKeepsItsRole: a transaction keeps the role that it began with, so one that
// was open when the function was replaced must end before the next files close a table to that role.
func TestTheReleaseWaitsForEachTransactionThatKeepsItsRole(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	earlier, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	release, releasePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	wait, err := migrationFiles.ReadFile("migrations/20261225163011_role_for_build_wait.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	waited := startRowSecurityStatement(t, ctx, release, string(wait))
	testwait.UntilBeforeAnswer(t, "the release to wait for the earlier transaction", "the release", waited, func() (bool, bool) {
		var asleep bool
		if err := database.Pool.QueryRow(ctx, `select coalesce(bool_or(wait_event = 'PgSleep'), false)
			from pg_stat_activity where pid = $1`, releasePID).Scan(&asleep); err != nil {
			t.Fatal(err)
		}
		return asleep, asleep
	})
	beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if err := earlier.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the release to go on beside a transaction that began later", waited); err != nil {
		t.Fatal(err)
	}
}

// TestARequestOfThisBuildWorksAsTheOwnerWhileNothingIsHidden holds the step that this build sends: 1. The open role has no
// right on a table that is closed to requests, and handlers still read such tables. So the step goes up once, in a change
// of its own that does nothing else, after the last release whose handlers read one has left production. That change turns
// this test around.
func TestARequestOfThisBuildWorksAsTheOwnerWhileNothingIsHidden(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	changeRow(t, database, `
		create table public.step_asked (step integer, answer text);
		alter function public.dispatch_role_for_build(integer) rename to dispatch_role_for_step;
		create function public.dispatch_role_for_build(build_step integer) returns text
		language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
		declare
			answer text := public.dispatch_role_for_step(build_step);
		begin
			insert into public.step_asked values (build_step, answer);
			return answer;
		end $$;
		revoke all on function public.dispatch_role_for_build(integer) from public;
		grant execute on function public.dispatch_role_for_build(integer) to dispatch_app`)
	request, err := OpenRequestPool(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	reader := WithViewer(ctx, Viewer{Person: "carol@example.com", Open: true})
	works := func(when, asked, want string) {
		t.Helper()
		changeRow(t, database, `truncate public.step_asked`)
		var role string
		if err := request.QueryRow(reader, `select current_user::text`).Scan(&role); err != nil || role != want {
			t.Errorf("%s, a request works as %q (%v), want %s", when, role, err, want)
		}
		contentWant(t, database, `select coalesce(string_agg(step || ' ' || answer, ', '), 'nothing') from public.step_asked`, asked)
	}
	works("while nothing is hidden", "1 none", database.Pool.Config().ConnConfig.User)
	turnRowSecurityOnForTest(t, database)
	works("with row security on", "1 dispatch_app", RequestRole)
}
