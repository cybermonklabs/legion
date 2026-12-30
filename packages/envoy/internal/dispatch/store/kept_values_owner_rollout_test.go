package store

import (
	"strings"
	"testing"
)

const keptValuesOwnerVersion = 20261229122528

func TestAConnectionOpenAcrossTheMigrationKeepsItsCounts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, keptValuesOwnerVersion))
	execFixture(t, ctx, database, "seed the sources", keptValueSources)
	conn := connectForTest(t, ctx, database)
	write := func(when, statements string, want keptValues) {
		t.Helper()
		if _, err := conn.Exec(ctx, statements); err != nil {
			t.Fatalf("write %s the migration: %v", when, err)
		}
		if got := readKeptValues(t, database.Pool); got != want {
			t.Errorf("the write %s the migration keeps %+v, want %+v", when, got, want)
		}
	}
	write("before", seenEvent+`; `+seenReply(5, 4, "13:00"), keptValues{"ses-a 3 01-04", "alice ses-a 4"})
	if err := database.MigrateThrough(ctx, keptValuesOwnerVersion); err != nil {
		t.Fatal(err)
	}
	write("after", seenAsk+`; `+seenReply(6, 1, "14:00"), keptValues{"ses-a 4 01-04", "alice ses-a 5"})
}

const keptValueOwner = `
	grant usage, create on schema public to the_owner;
	grant temporary on database the_database to the_owner;
	grant select, insert, update, delete on all tables in schema public to the_owner;
	do $own$
	declare
		routine regprocedure;
		root text;
	begin
		for routine in
			select p.oid::regprocedure from pg_catalog.pg_proc p
			where p.pronamespace = 'public'::regnamespace and p.proowner = current_user::regrole
		loop
			execute format('grant execute on function %s to the_owner', routine);
		end loop;
		foreach root in array array[
			'kept_values_settle',
			'agent_activity_events_owed', 'agent_activity_events_truncated',
			'agent_activity_asks_owed', 'agent_activity_asks_truncated',
			'agent_activity_issue_closed_owed',
			'agent_roster_kept', 'agent_roster_cleared',
			'user_agent_unread_messages_owed', 'user_agent_unread_messages_truncated',
			'user_agent_unread_read_owed', 'user_agent_unread_state_owed',
			'user_agent_unread_reply_read_owed', 'user_agent_unread_refresh_every_pair'
		] loop
			execute format('alter function public.%I() owner to the_owner', root);
		end loop;
	end $own$`

// A role that owns the functions but not the source tables would still be filtered by their row policies.
func TestAMemberOfTheOwnersRoleKeepsItsCounts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	execFixture(t, ctx, database, "seed the sources", keptValueSources)
	owner := "kept_value_owner_" + randomDatabaseSuffix(t)
	execFixture(t, ctx, database, "make the owner", "create role "+owner+" nologin")
	t.Cleanup(func() { dropRoleAfterTestDatabase(t, database, owner) })
	execFixture(t, ctx, database, "make the login a member", "grant "+owner+" to current_user with set true, inherit true")
	execFixture(t, ctx, database, "give the owner the functions", strings.NewReplacer(
		"the_owner", owner, "the_database", database.Pool.Config().ConnConfig.Database).Replace(keptValueOwner))
	conn := connectForTest(t, ctx, database)
	if _, err := conn.Exec(ctx, seenReply(5, 4, "13:00")); err != nil {
		t.Fatalf("the member's write was refused: %v", err)
	}
	if got, want := readKeptValues(t, database.Pool), (keptValues{"ses-a 3 01-03", "alice ses-a 4"}); got != want {
		t.Errorf("the member's write keeps %+v, want %+v", got, want)
	}
	var ranAs string
	if err := conn.QueryRow(ctx, `select pg_get_userbyid(relowner) from pg_catalog.pg_class
		where oid = 'pg_temp.user_agent_unread_parents'::regclass`).Scan(&ranAs); err != nil {
		t.Fatalf("read the owner of the write's temporary tables: %v", err)
	}
	if ranAs != owner {
		t.Errorf("the member's write ran the trigger functions as %s, want %s", ranAs, owner)
	}
}
