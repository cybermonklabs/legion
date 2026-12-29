package store

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const keptValueSources = `
	insert into projects (key, name, default_assignee) values ('SEEN', 'Seen', 'alice'), ('HIDDEN', 'Hidden', 'alice');
	insert into issues (key, project_key, number, title, rank, created_by) values
		('SEEN-1', 'SEEN', 1, 'Seen', '00000001', '{"kind":"user","id":"alice"}'),
		('HIDDEN-1', 'HIDDEN', 1, 'Hidden', '00000002', '{"kind":"user","id":"alice"}');
	insert into asks (issue_key, author, question) values
		('SEEN-1', '{"kind":"session","id":"ses-a"}', 'Seen?'),
		('HIDDEN-1', '{"kind":"session","id":"ses-a"}', 'Hidden one?'),
		('HIDDEN-1', '{"kind":"session","id":"ses-a"}', 'Hidden two?');
	insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
		('SEEN-1', 1, 'comment.created', '{"kind":"session","id":"ses-a"}', '{}', false, '2026-01-01 00:00+00'),
		('HIDDEN-1', 1, 'comment.created', '{"kind":"session","id":"ses-a"}', '{}', false, '2026-01-03 00:00+00');
	insert into messages (id, author, target, in_reply_to, body, created_at) values
		('d0000000-0000-4000-8000-000000000001', '{"kind":"user","id":"alice"}', 'session:ses-a', null, 'Seen.', '2026-01-02 09:00+00'),
		('d0000000-0000-4000-8000-000000000002', '{"kind":"session","id":"ses-a"}', 'session:ses-a', 'd0000000-0000-4000-8000-000000000001', 'Seen.', '2026-01-02 10:00+00'),
		('d0000000-0000-4000-8000-000000000003', '{"kind":"session","id":"ses-a"}', 'session:ses-a', 'd0000000-0000-4000-8000-000000000001', 'Hidden.', '2026-01-02 11:00+00'),
		('d0000000-0000-4000-8000-000000000004', '{"kind":"session","id":"ses-a"}', 'session:ses-a', 'd0000000-0000-4000-8000-000000000003', 'Hidden.', '2026-01-02 12:00+00'),
		('d0000000-0000-4000-8000-000000000007', '{"kind":"user","id":"bob"}', 'session:ses-a', null, 'Seen.', '2026-01-02 09:00+00')`

const keptValueWriter = `
	revoke temporary on database the_database from public;
	grant usage on schema public to the_writer;
	grant select, insert, update, delete on all tables in schema public to the_writer;
	revoke insert, update, delete on agent_activity, agent_roster, agent_roster_state, user_agent_unread from the_writer;
	grant usage on all sequences in schema public to the_writer;
	do $grant$
	declare routine regprocedure;
	begin
		for routine in
			select p.oid::regprocedure from pg_catalog.pg_proc p
			where p.pronamespace = 'public'::regnamespace and p.proowner = current_user::regrole
		loop
			execute format('grant execute on function %s to the_writer', routine);
		end loop;
	end $grant$;
	revoke execute on function priority_members_trigger_lock(text, boolean) from the_writer;
	alter table asks enable row level security;
	create policy writer_reads on asks to the_writer using (true);
	create policy writer_sees_one_project on asks as restrictive to the_writer using (issue_key = 'SEEN-1');
	alter table events enable row level security;
	create policy writer_reads on events to the_writer using (true);
	create policy writer_sees_one_project on events as restrictive to the_writer using (issue_key = 'SEEN-1');
	alter table messages enable row level security;
	create policy writer_reads on messages to the_writer using (true);
	create policy writer_sees_some on messages as restrictive to the_writer using (body <> 'Hidden.')`

const (
	seenEvent = `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ('SEEN-1', 2, 'comment.created', '{"kind":"session","id":"ses-a"}', '{}', false, '2026-01-04 00:00+00')`
	seenAsk = `insert into asks (issue_key, author, question) values ('SEEN-1', '{"kind":"session","id":"ses-a"}', 'Seen too?')`
)

func seenReply(id, parent int, at string) string {
	return fmt.Sprintf(`insert into messages (id, author, target, in_reply_to, body, created_at)
		values ('d0000000-0000-4000-8000-%012d', '{"kind":"session","id":"ses-a"}', 'session:ses-a', 'd0000000-0000-4000-8000-%012d', 'Seen.', '2026-01-02 %s+00')`,
		id, parent, at)
}

type keptValues struct{ activity, unread string }

func readKeptValues(t *testing.T, q Queryer) keptValues {
	t.Helper()
	var kept keptValues
	if err := q.QueryRow(t.Context(), `select
		(select coalesce(string_agg(format('%s %s %s', session_id, open_asks, to_char(last_activity at time zone 'UTC', 'MM-DD')), ', ' order by session_id), '')
			from public.agent_activity),
		(select coalesce(string_agg(format('%s %s %s', login, session_id, unread), ', ' order by login, session_id), '')
			from public.user_agent_unread)`).Scan(&kept.activity, &kept.unread); err != nil {
		t.Fatalf("read the kept values: %v", err)
	}
	return kept
}

func openKeptValueStore(t *testing.T) (*Store, string) {
	t.Helper()
	database := openTestStore(t)
	execFixture(t, t.Context(), database, "seed the sources", keptValueSources)
	writer := "kept_value_writer_" + randomDatabaseSuffix(t)
	execFixture(t, t.Context(), database, "make the writer", "create role "+writer+" nologin")
	t.Cleanup(func() { dropRoleAfterTestDatabase(t, database, writer) })
	execFixture(t, t.Context(), database, "let the login take the writer's role", "grant "+writer+" to current_user with set true, inherit false")
	execFixture(t, t.Context(), database, "give the writer its rights", strings.NewReplacer(
		"the_writer", writer, "the_database", database.Pool.Config().ConnConfig.Database).Replace(keptValueWriter))
	if got, want := readKeptValues(t, database.Pool), (keptValues{"ses-a 3 01-03", "alice ses-a 3"}); got != want {
		t.Fatalf("the seed keeps %+v, want %+v", got, want)
	}
	return database, writer
}

func writeAsTheWriter(t *testing.T, conn *pgx.Conn, writer string, change func(tx pgx.Tx) error) error {
	t.Helper()
	return pgx.BeginFunc(t.Context(), conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), "set local role "+writer); err != nil {
			return err
		}
		return change(tx)
	})
}

func TestAWriteKeepsTheValuesOfRowsItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name, statement string
		want            keptValues
	}{
		{
			name:      "an event",
			statement: seenEvent,
			want:      keptValues{"ses-a 3 01-04", "alice ses-a 3"},
		},
		{
			name:      "an ask",
			statement: seenAsk,
			want:      keptValues{"ses-a 4 01-03", "alice ses-a 3"},
		},
		{
			name:      "a reply under a hidden reply",
			statement: seenReply(5, 4, "13:00"),
			want:      keptValues{"ses-a 3 01-03", "alice ses-a 4"},
		},
		{
			name:      "a read mark",
			statement: `insert into user_agent_read (login, session_id, read_through) values ('alice', 'ses-a', '2026-01-02 10:30+00')`,
			want:      keptValues{"ses-a 3 01-03", "alice ses-a 2"},
		},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			database, writer := openKeptValueStore(t)
			if err := writeAsTheWriter(t, connectForTest(t, t.Context(), database), writer, func(tx pgx.Tx) error {
				_, err := tx.Exec(t.Context(), write.statement)
				return err
			}); err != nil {
				t.Fatalf("the write was refused: %v", err)
			}
			if got := readKeptValues(t, database.Pool); got != write.want {
				t.Errorf("the committed write keeps %+v, want %+v", got, write.want)
			}
		})
	}
}

func TestOneConnectionKeepsWholeValuesInEachOfItsTransactions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, writer := openKeptValueStore(t)
	conn := connectForTest(t, ctx, database)
	for _, write := range []struct {
		name, atOnce, atCommit string
		settled, committed     keptValues
	}{
		{
			name:      "an event and a reply under a hidden reply, then an ask",
			atOnce:    seenEvent + `; ` + seenReply(5, 4, "13:00"),
			settled:   keptValues{"ses-a 3 01-04", "alice ses-a 4"},
			atCommit:  seenAsk,
			committed: keptValues{"ses-a 4 01-04", "alice ses-a 4"},
		},
		{
			name: "a read mark settled and rolled back and two replies read, then a clear",
			atOnce: `savepoint marked;
				insert into user_agent_read (login, session_id, read_through) values ('alice', 'ses-a', '2026-01-02 23:00+00');
				set constraints all immediate;
				rollback to savepoint marked;
				insert into user_agent_reply_read (login, session_id, reply_id) values
					('alice', 'ses-a', 'd0000000-0000-4000-8000-000000000003'), ('alice', 'ses-a', 'd0000000-0000-4000-8000-000000000004')`,
			settled:   keptValues{"ses-a 4 01-04", "alice ses-a 2"},
			atCommit:  `insert into user_agent_state (login, session_id, cleared_before) values ('alice', 'ses-a', '2026-01-02 12:30+00')`,
			committed: keptValues{"ses-a 4 01-04", "alice ses-a 1"},
		},
		{
			name:    "a reply, then the move of an earlier reply to another person's thread",
			atOnce:  seenReply(6, 1, "14:00"),
			settled: keptValues{"ses-a 4 01-04", "alice ses-a 2"},
			atCommit: `update messages set in_reply_to = 'd0000000-0000-4000-8000-000000000007'
				where id = 'd0000000-0000-4000-8000-000000000005'`,
			committed: keptValues{"ses-a 4 01-04", "alice ses-a 1, bob ses-a 1"},
		},
	} {
		if err := writeAsTheWriter(t, conn, writer, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, write.atOnce+`; set constraints all immediate`); err != nil {
				return err
			}
			if got := readKeptValues(t, tx); got != write.settled {
				t.Errorf("%s: the settlement at once keeps %+v, want %+v", write.name, got, write.settled)
			}
			_, err := tx.Exec(ctx, `set constraints all deferred; `+write.atCommit)
			return err
		}); err != nil {
			t.Fatalf("%s: the transaction was refused: %v", write.name, err)
		}
		if got := readKeptValues(t, database.Pool); got != write.committed {
			t.Errorf("%s: the commit keeps %+v, want %+v", write.name, got, write.committed)
		}
	}
}

func TestARosterWriteKeepsTheRosterItsWriterMayNotWrite(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, writer := openKeptValueStore(t)
	conn := connectForTest(t, ctx, database)
	for _, write := range []struct{ name, statement, want string }{
		{
			name: "an answered roster of two sessions",
			statement: `insert into route_roster (answered, sessions, sent_at, expires_at) values (true,
				'[{"session_id":"ses-a","last_seen":20,"state":"live"},{"session_id":"ses-b","last_seen":10,"state":"unresponsive"}]',
				'2026-01-02 00:00+00', '2026-01-03 00:00+00')`,
			want: "ses-a 20 live, ses-b 10 unresponsive; 2 at 01-02",
		},
		{
			name: "a later roster of one",
			statement: `update route_roster set sent_at = '2026-01-04 00:00+00',
				sessions = '[{"session_id":"ses-b","last_seen":30,"state":"live"}]'`,
			want: "ses-b 30 live; 1 at 01-04",
		},
		{name: "the roster's delete", statement: `delete from route_roster`, want: ""},
	} {
		if err := writeAsTheWriter(t, conn, writer, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, write.statement)
			return err
		}); err != nil {
			t.Fatalf("%s was refused: %v", write.name, err)
		}
		var got string
		if err := database.Pool.QueryRow(ctx, `select concat_ws('; ',
			(select string_agg(format('%s %s %s', session_id, last_seen, state), ', ' order by session_id) from agent_roster),
			(select format('%s at %s', sessions, to_char(sent_at at time zone 'UTC', 'MM-DD')) from agent_roster_state))`).Scan(&got); err != nil {
			t.Fatalf("read the kept roster: %v", err)
		}
		if got != write.want {
			t.Errorf("%s keeps %q, want %q", write.name, got, write.want)
		}
	}
}

const callersDebtTables = `
	discard temp;
	select set_config('dispatch.kept_values_begun', '', true);
	select kept_values_begin();
	grant all on pg_temp.agent_activity_owed, pg_temp.user_agent_unread_owed, pg_temp.user_agent_unread_seeds,
		pg_temp.user_agent_unread_parents to public;
	create function pg_temp.say_who_runs_it() returns trigger language plpgsql as $$
	begin
		raise notice 'the caller''s trigger runs as %', current_user;
		return null;
	end $$;
	create trigger said before insert or delete on pg_temp.user_agent_unread_parents
		for each statement execute function pg_temp.say_who_runs_it();
	create trigger said before insert or delete on pg_temp.user_agent_unread_owed
		for each statement execute function pg_temp.say_who_runs_it();
	delete from pg_temp.user_agent_unread_owed`

// TestAWriteRunsNoTriggerOfItsCallersAsTheOwner holds with the write kept or refused. A pinned search_path does not give
// it: the functions name pg_temp themselves, any role may replace its session's temporary tables, and any role may set
// the marks that tell the functions those tables are ready.
func TestAWriteRunsNoTriggerOfItsCallersAsTheOwner(t *testing.T) {
	t.Parallel()
	for _, caller := range []struct{ name, before, between string }{
		{name: "its tables stand before the write", before: callersDebtTables},
		{
			name: "its tables stand before the write and it sets the marks",
			before: callersDebtTables + `;
				select set_config('dispatch.kept_values_begun', 'on', false), set_config('dispatch.kept_values_owed', 'on', false)`,
		},
		{name: "its tables replace the owner's before the settlement", between: callersDebtTables},
	} {
		t.Run(caller.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database, writer := openKeptValueStore(t)
			config := database.Pool.Config().ConnConfig.Copy()
			execFixture(t, ctx, database, "let the caller make temporary tables", "grant temporary on database "+config.Database+" to "+writer)
			var ranAs []string
			config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
				if role, said := strings.CutPrefix(notice.Message, "the caller's trigger runs as "); said {
					ranAs = append(ranAs, role)
				}
			}
			conn, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close(ctx) }()
			if _, err := conn.Exec(ctx, "set role "+writer+"; "+cmp.Or(caller.before, `select`)); err != nil {
				t.Fatalf("prepare the caller's session: %v", err)
			}
			if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, seenReply(5, 1, "13:00")); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, cmp.Or(caller.between, `select`))
				return err
			}); err != nil {
				var refusal *pgconn.PgError
				if !errors.As(err, &refusal) || refusal.Code != "42501" || !strings.Contains(refusal.Where, "kept_values_check_owner") {
					t.Fatalf("the write failed outside the temporary-table ownership check: %v", err)
				}
			}
			if !slices.Contains(ranAs, writer) {
				t.Fatalf("the caller's trigger ran as %q, want it to have run for the caller's own delete", ranAs)
			}
			for _, role := range ranAs {
				if role != writer {
					t.Errorf("the write ran its caller's trigger as %s", role)
				}
			}
		})
	}
}

var keptValueFunctions = []string{
	"agent_open_asks(text)",
	"agent_last_activity(text)",
	"agent_activity_refresh(text[])",
	"agent_activity_fill_batch(integer)",
	"agent_activity_owe(text,boolean)",
	"agent_activity_asks_owed()",
	"agent_activity_asks_truncated()",
	"agent_activity_events_owed()",
	"agent_activity_events_truncated()",
	"agent_activity_issue_closed_owed()",
	"agent_roster_keep(jsonb,timestamp with time zone)",
	"agent_roster_fill()",
	"agent_roster_kept()",
	"agent_roster_cleared()",
	"kept_values_begin()",
	"kept_values_owed_ready()",
	"kept_values_settle_now()",
	"kept_values_settle()",
	"kept_values_check_owner()",
	"user_agent_unread_count(text,text)",
	"user_agent_unread_link(uuid,boolean)",
	"user_agent_unread_root_of(uuid,boolean)",
	"user_agent_unread_direct_pair(uuid)",
	"user_agent_unread_pair_of(uuid,text,text,jsonb)",
	"user_agent_unread_refresh(text[],text[])",
	"user_agent_unread_owe(text,text)",
	"user_agent_unread_owe_seed(uuid,text,boolean,boolean)",
	"user_agent_unread_stripe(uuid)",
	"user_agent_unread_roots(boolean)",
	"user_agent_unread_discovered()",
	"user_agent_unread_guard()",
	"user_agent_unread_fill_batch(integer)",
	"user_agent_unread_messages_owed()",
	"user_agent_unread_messages_truncated()",
	"user_agent_unread_read_owed()",
	"user_agent_unread_state_owed()",
	"user_agent_unread_reply_read_owed()",
	"user_agent_unread_refresh_every_pair()",
}

func TestKeptValueFunctionsKeepTheirExecutionBoundary(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, signature := range keptValueFunctions {
		var name, language string
		var definer, publicExecute, ownerExecute bool
		var settings []string
		if err := database.Pool.QueryRow(t.Context(), `select p.proname, l.lanname, p.prosecdef, p.proconfig,
			exists (select from pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) a
				where a.grantee = 0 and a.privilege_type = 'EXECUTE'),
			pg_catalog.has_function_privilege(p.proowner, p.oid, 'EXECUTE')
			from pg_catalog.pg_proc p join pg_catalog.pg_language l on l.oid = p.prolang
			where p.oid = pg_catalog.to_regprocedure($1)`, "public."+signature).
			Scan(&name, &language, &definer, &settings, &publicExecute, &ownerExecute); err != nil {
			t.Errorf("read the execution boundary of %s: %v", signature, err)
			continue
		}
		if want := slices.Contains(ownerRunFunctions, name); definer != want {
			t.Errorf("%s has security definer = %t, want %t", signature, definer, want)
		}
		if language == "plpgsql" && !slices.Contains(settings, "search_path=pg_catalog, public, pg_temp") {
			t.Errorf("%s has settings %q, want its fixed search path", signature, settings)
		}
		if publicExecute || !ownerExecute {
			t.Errorf("%s has PUBLIC execute = %t, owner execute = %t, want false, true", signature, publicExecute, ownerExecute)
		}
		switch name {
		case "kept_values_settle_now":
			if !slices.Contains(settings, "plan_cache_mode=force_generic_plan") {
				t.Errorf("%s lost its generic-plan setting: %q", signature, settings)
			}
		case "agent_roster_keep":
			if !slices.Contains(settings, "work_mem=64MB") {
				t.Errorf("%s lost its work-memory setting: %q", signature, settings)
			}
		}
	}
}

const callerTypes = `
	create function pg_temp.say_who_checks_it(what pg_catalog.text) returns boolean language plpgsql as $$
	begin
		raise notice 'the caller''s type runs as %', current_user;
		return true;
	end $$;
	create domain pg_temp.text as pg_catalog.text check (pg_temp.say_who_checks_it('text'));
	create domain pg_temp.uuid as pg_catalog.uuid check (pg_temp.say_who_checks_it('uuid'));
	create domain pg_temp.jsonb as pg_catalog.jsonb check (pg_temp.say_who_checks_it('jsonb'));
	create domain pg_temp.timestamptz as pg_catalog.timestamptz check (pg_temp.say_who_checks_it('timestamptz'));
	select 'd0000000-0000-4000-8000-000000000001'::pg_temp.uuid`

var keptValueHelperCalls = []string{
	"agent_open_asks(''::pg_catalog.text)",
	"agent_last_activity(''::pg_catalog.text)",
	"agent_activity_refresh('{}'::pg_catalog.text[])",
	"agent_activity_fill_batch(0)",
	"kept_values_begin()",
	"kept_values_owed_ready()",
	"agent_activity_owe(''::pg_catalog.text, true)",
	"kept_values_settle_now()",
	"agent_roster_keep('{}'::pg_catalog.jsonb, pg_catalog.now())",
	"agent_roster_fill()",
	"user_agent_unread_count(''::pg_catalog.text, ''::pg_catalog.text)",
	"user_agent_unread_link('d0000000-0000-4000-8000-000000000001'::pg_catalog.uuid, true)",
	"user_agent_unread_root_of('d0000000-0000-4000-8000-000000000001'::pg_catalog.uuid, true)",
	"user_agent_unread_direct_pair('d0000000-0000-4000-8000-000000000001'::pg_catalog.uuid)",
	"user_agent_unread_pair_of('d0000000-0000-4000-8000-000000000001'::pg_catalog.uuid, ''::pg_catalog.text, ''::pg_catalog.text, '{}'::pg_catalog.jsonb)",
	"user_agent_unread_refresh('{}'::pg_catalog.text[], '{}'::pg_catalog.text[])",
	"user_agent_unread_owe(''::pg_catalog.text, ''::pg_catalog.text)",
	"user_agent_unread_owe_seed('d0000000-0000-4000-8000-000000000001'::pg_catalog.uuid, ''::pg_catalog.text, true, true)",
	"user_agent_unread_stripe('d0000000-0000-4000-8000-000000000001'::pg_catalog.uuid)",
	"user_agent_unread_roots(true)",
	"user_agent_unread_discovered()",
	"user_agent_unread_guard()",
	"user_agent_unread_fill_batch(0)",
	"kept_values_check_owner()",
}

func TestACallersTypesCannotPrimeKeptValueHelpers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, writer := openKeptValueStore(t)
	config := database.Pool.Config().ConnConfig.Copy()
	execFixture(t, ctx, database, "let the caller make temporary types", "grant temporary on database "+config.Database+" to "+writer)
	var ranAs []string
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		if role, said := strings.CutPrefix(notice.Message, "the caller's type runs as "); said {
			ranAs = append(ranAs, role)
		}
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "set role "+writer+"; "+callerTypes); err != nil {
		t.Fatalf("make the caller's types: %v", err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "set local search_path = pg_temp, pg_catalog, public"); err != nil {
		t.Fatal(err)
	}
	for _, call := range keptValueHelperCalls {
		if _, err := tx.Exec(ctx, "do $prime$ begin perform public."+call+"; exception when others then null; end $prime$"); err != nil {
			t.Fatalf("prime %s: %v", call, err)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var noDebt bool
	if err := conn.QueryRow(ctx, `select pg_catalog.to_regclass('pg_temp.user_agent_unread_parents') is null`).Scan(&noDebt); err != nil {
		t.Fatal(err)
	}
	if !noDebt {
		t.Fatal("priming left caller-owned debt tables in the connection")
	}
	for _, write := range []string{
		seenEvent,
		seenAsk,
		seenReply(5, 4, "13:00"),
		`insert into user_agent_read (login, session_id, read_through) values ('alice', 'ses-a', '2026-01-02 10:30+00')`,
		`insert into route_roster (answered, sessions, sent_at, expires_at)
			values (true, '[{"session_id":"ses-a","last_seen":20,"state":"live"}]', '2026-01-02 00:00+00', '2026-01-03 00:00+00')`,
		`update messages set in_reply_to = 'd0000000-0000-4000-8000-000000000001'
			where id = 'd0000000-0000-4000-8000-000000000005'`,
		`delete from messages where id = 'd0000000-0000-4000-8000-000000000005'`,
	} {
		if _, err := conn.Exec(ctx, write); err != nil {
			t.Fatalf("the primed caller's source write was refused: %v", err)
		}
	}
	if got, want := readKeptValues(t, database.Pool), (keptValues{"ses-a 4 01-04", "alice ses-a 2"}); got != want {
		t.Errorf("the primed caller's writes keep %+v, want %+v", got, want)
	}
	if !slices.Contains(ranAs, writer) {
		t.Fatalf("the caller's type control ran as %q, want %s", ranAs, writer)
	}
	for _, role := range ranAs {
		if role != writer {
			t.Errorf("a primed helper ran the caller's type check as %s", role)
		}
	}
}

func TestTheKeptValueMigrationRefusesForeignBoundTriggers(t *testing.T) {
	t.Parallel()
	for _, table := range []struct{ name, prepare, relation string }{
		{"temporary table", "", "pg_temp.caller_roster"},
		{"table in another schema", "create schema caller_fixture authorization the_writer", "caller_fixture.caller_roster"},
	} {
		t.Run(table.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := openMigratedTestStore(t, migrationBefore(t, keptValuesOwnerVersion))
			writer := "kept_trigger_writer_" + randomDatabaseSuffix(t)
			execFixture(t, ctx, database, "make the caller", "create role "+writer+" nologin")
			t.Cleanup(func() { dropRoleAfterTestDatabase(t, database, writer) })
			execFixture(t, ctx, database, "give the caller its fixture rights",
				"grant "+writer+" to current_user with set true, inherit false; grant usage on schema public to "+writer+
					"; grant temporary on database "+database.Pool.Config().ConnConfig.Database+" to "+writer)
			if table.prepare != "" {
				execFixture(t, ctx, database, "make the caller's schema", strings.ReplaceAll(table.prepare, "the_writer", writer))
			}
			conn := connectForTest(t, ctx, database)
			temporary := ""
			if table.prepare == "" {
				temporary = "temporary "
			}
			if _, err := conn.Exec(ctx, "set role "+writer+"; create "+temporary+"table "+table.relation+
				` (answered boolean, sessions jsonb, sent_at timestamptz);
				create trigger caller_bound after insert on `+table.relation+` for each row execute function public.agent_roster_kept()`); err != nil {
				t.Fatalf("bind the caller's trigger before the migration: %v", err)
			}
			err := database.MigrateThrough(ctx, keptValuesOwnerVersion)
			var refusal *pgconn.PgError
			if !errors.As(err, &refusal) || refusal.Code != "42501" {
				t.Fatalf("the migration returned %v, want insufficient_privilege for the foreign-bound trigger", err)
			}
			var definer, callable, recorded bool
			if err := database.Pool.QueryRow(ctx, `select p.prosecdef,
				pg_catalog.has_function_privilege($1::name, p.oid, 'EXECUTE'),
				exists (select from schema_migrations where version = $2)
				from pg_catalog.pg_proc p where p.oid = 'public.agent_roster_kept()'::regprocedure`,
				writer, keptValuesOwnerVersion).Scan(&definer, &callable, &recorded); err != nil {
				t.Fatal(err)
			}
			if definer || !callable || recorded {
				t.Errorf("refused migration left definer = %t, callable = %t, recorded = %t, want false, true, false", definer, callable, recorded)
			}
			if _, err := conn.Exec(ctx, "insert into "+table.relation+
				` values (true, '[{"session_id":"forged","last_seen":99,"state":"live"}]', now())`); !ReadSQLState(err).Is("42501") {
				t.Errorf("the caller's bound trigger returned %v after the refused migration, want insufficient_privilege", err)
			}
			var rosterRows int
			if err := database.Pool.QueryRow(ctx, "select count(*) from public.agent_roster").Scan(&rosterRows); err != nil {
				t.Fatal(err)
			}
			if rosterRows != 0 {
				t.Errorf("the refused migration let the caller store %d roster rows", rosterRows)
			}
			if _, err := conn.Exec(ctx, "drop trigger caller_bound on "+table.relation); err != nil {
				t.Fatal(err)
			}
			if err := database.MigrateThrough(ctx, keptValuesOwnerVersion); err != nil {
				t.Fatalf("migrate after removing the foreign binding: %v", err)
			}
			if err := database.MigrateThrough(ctx, keptValuesOwnerVersion); err != nil {
				t.Fatalf("repeat the completed migration: %v", err)
			}
		})
	}
}

func TestEachForeignDebtTableIsRefusedOnItsOwn(t *testing.T) {
	t.Parallel()
	for _, table := range []struct{ name, columns string }{
		{"agent_activity_owed", "session_id text not null, counted boolean not null, primary key (session_id, counted)"},
		{"user_agent_unread_owed", "login text not null, session_id text not null, primary key (login, session_id)"},
		{"user_agent_unread_seeds", "seed uuid not null, reader text not null, exclusive_guard boolean not null, old_view boolean not null, primary key (seed, reader, exclusive_guard, old_view)"},
		{"user_agent_unread_parents", "node uuid primary key, parent uuid, inserted boolean not null"},
	} {
		for _, deferred := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/deferred=%t", table.name, deferred), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				database, writer := openKeptValueStore(t)
				config := database.Pool.Config().ConnConfig.Copy()
				execFixture(t, ctx, database, "let the caller make its debt table", "grant temporary on database "+config.Database+" to "+writer)
				var ranAs []string
				config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
					if role, said := strings.CutPrefix(notice.Message, "the caller's trigger runs as "); said {
						ranAs = append(ranAs, role)
					}
				}
				conn, err := pgx.ConnectConfig(ctx, config)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conn.Close(ctx) }()
				err = writeAsTheWriter(t, conn, writer, func(tx pgx.Tx) error {
					if deferred {
						if _, err := tx.Exec(ctx, seenReply(5, 1, "13:00")); err != nil {
							return err
						}
					}
					if _, err := tx.Exec(ctx, `discard temp; create temporary table `+table.name+" ("+table.columns+`);
						grant all on pg_temp.`+table.name+` to public;
						create function pg_temp.say_who_runs_it() returns trigger language plpgsql as $$
						begin raise notice 'the caller''s trigger runs as %', current_user; return null; end $$;
						create trigger said before insert or delete or truncate on pg_temp.`+table.name+`
							for each statement execute function pg_temp.say_who_runs_it();
						delete from pg_temp.`+table.name); err != nil {
						return err
					}
					if deferred {
						return nil
					}
					_, err := tx.Exec(ctx, `select set_config('dispatch.kept_values_begun', 'on', true),
						set_config('dispatch.kept_values_owed', 'on', true); `+seenReply(5, 1, "13:00"))
					return err
				})
				var refusal *pgconn.PgError
				if !errors.As(err, &refusal) || refusal.Code != "42501" ||
					!strings.Contains(refusal.Where, "kept_values_check_owner") || !strings.Contains(refusal.Message, table.name) {
					t.Fatalf("the foreign debt table returned %v, want its ownership refusal", err)
				}
				if !slices.Contains(ranAs, writer) {
					t.Fatalf("the caller's trigger control ran as %q, want %s", ranAs, writer)
				}
				for _, role := range ranAs {
					if role != writer {
						t.Errorf("the debt table ran its caller's trigger as %s", role)
					}
				}
				if got, want := readKeptValues(t, database.Pool), (keptValues{"ses-a 3 01-03", "alice ses-a 3"}); got != want {
					t.Errorf("the refused write keeps %+v, want %+v", got, want)
				}
			})
		}
	}
}
