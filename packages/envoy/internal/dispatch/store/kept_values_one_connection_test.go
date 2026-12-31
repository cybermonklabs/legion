package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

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

const everythingOfPublicToTheOwner = `
	do $own$
	declare
		change text;
	begin
		for change in
			select format('alter table %s owner to the_owner', c.oid::regclass) from pg_class c
			where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'S')
				and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid
					and (d.deptype = 'e' or c.relkind = 'S' and d.deptype in ('a', 'i')))
			union all
			select format('alter routine %s owner to the_owner', p.oid::regprocedure) from pg_proc p
			where p.pronamespace = 'public'::regnamespace
				and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
		loop
			execute change;
			commit;
		end loop;
	end $own$`

func requestPoolOfAPlainOwner(t *testing.T, system *Store) *Pool {
	t.Helper()
	request, err := OpenRequestPoolForTest(t.Context(), system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if readText(t, system, `select rolsuper::text from pg_roles where rolname = session_user`) == "false" {
		return request
	}
	owner := "kept_value_login_" + randomDatabaseSuffix(t)
	execFixture(t, t.Context(), system, "make the owner", "create role "+owner+" nologin nosuperuser")
	t.Cleanup(func() { dropRoleAfterTestDatabase(t, system, owner) })
	execFixture(t, t.Context(), system, "let the owner take the request role", "grant "+RequestRole+" to "+owner+" with set true, inherit false")
	execFixture(t, t.Context(), system, "give the owner the schema", strings.ReplaceAll(everythingOfPublicToTheOwner, "the_owner", owner))
	return poolAsLogin(t, request, owner)
}

// TestARequestAndAnOwnerRuleKeepWholeValuesOnOneConnection writes through a login that is no superuser, because PostgreSQL
// refuses a superuser neither the owner's functions nor another role's temporary tables.
func TestARequestAndAnOwnerRuleKeepWholeValuesOnOneConnection(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name    string
		asOwner []bool
	}{
		{"the request writes first", []bool{false, true, false}},
		{"the owner rule writes first", []bool{true, false, true}},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			system := openTestStore(t)
			execFixture(t, t.Context(), system, "seed the sources", keptValueSources)
			execFixture(t, t.Context(), system, "hide a project", `update projects set visibility = 'private', owner = 'bob' where key = 'HIDDEN'`)
			request := requestPoolOfAPlainOwner(t, system)
			ctx := WithOwnerRules(WithViewer(t.Context(), Viewer{Person: "alice", Sees: []string{"SEEN"}}), "POST /probe", []OwnerRule{probeRule})
			var connections []int
			for i, statement := range []string{seenEvent, seenAsk, seenReply(5, 4, "13:00")} {
				if err := pgx.BeginFunc(ctx, request, func(tx pgx.Tx) error {
					write := func(tx pgx.Tx) error {
						var hidden, connection int
						if err := tx.QueryRow(ctx, `select (select count(*) from issues where key = 'HIDDEN-1'), pg_backend_pid()`).Scan(&hidden, &connection); err != nil {
							return err
						}
						if seen := hidden == 1; seen != order.asOwner[i] {
							t.Errorf("write %d sees the hidden issue = %t, want %t", i, seen, order.asOwner[i])
						}
						connections = append(connections, connection)
						_, err := tx.Exec(ctx, statement)
						return err
					}
					if order.asOwner[i] {
						return AsOwner(ctx, tx, probeRule, write)
					}
					return write(tx)
				}); err != nil {
					t.Fatalf("write %d, with the owner's rights = %t, was refused: %v", i, order.asOwner[i], err)
				}
			}
			if len(slices.Compact(connections)) != 1 {
				t.Fatalf("the writes ran on the connections %v, so none met what another role had made", connections)
			}
			if got, want := readKeptValues(t, system.Pool), (keptValues{"ses-a 4 01-04", "alice ses-a 4"}); got != want {
				t.Errorf("the writes keep %+v, want %+v", got, want)
			}
		})
	}
}
