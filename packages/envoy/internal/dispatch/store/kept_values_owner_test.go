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
