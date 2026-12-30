package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var keptValuesTriggerFunctions = []string{
	"agent_activity_asks_owed",
	"agent_activity_asks_truncated",
	"agent_activity_events_owed",
	"agent_activity_events_truncated",
	"agent_activity_issue_closed_owed",
	"agent_roster_cleared",
	"agent_roster_kept",
	"kept_values_settle",
	"user_agent_unread_messages_owed",
	"user_agent_unread_messages_truncated",
	"user_agent_unread_read_owed",
	"user_agent_unread_refresh_every_pair",
	"user_agent_unread_reply_read_owed",
	"user_agent_unread_state_owed",
}

func TestAWriterFiresTheKeptValuesTriggersWithoutTheRightToExecuteThem(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, _ := openActivityFillStore(t, latestVersion)
	conn := connectForTest(t, ctx, database)
	_, uncounted := conn.Exec(ctx, `set track_functions = 'pl'`)
	if uncounted != nil && !ReadSQLState(uncounted).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("count the calls of plpgsql functions: %v", uncounted)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	role := "kept_values_writer_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	for _, grant := range []string{
		"create role " + role + " nologin",
		"grant " + role + " to current_user with set true, inherit false",
		"grant all on all tables in schema public to " + role,
		"grant usage on all sequences in schema public to " + role,
		`do $$ declare ordinary regprocedure; begin
			execute format('grant temporary on database %I to ` + role + `', current_database());
			for ordinary in select oid from pg_proc where pronamespace = 'public'::regnamespace
				and prokind = 'f' and prorettype <> 'trigger'::regtype and proowner = current_user::regrole loop
				execute format('grant execute on function %s to ` + role + `', ordinary);
			end loop;
		end $$`,
	} {
		readerSQL(t, tx, grant)
	}

	names := func(query string, arguments ...any) []string {
		t.Helper()
		rows, err := tx.Query(ctx, query, arguments...)
		if err != nil {
			t.Fatal(err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	if open := names(`select name from unnest($1::text[]) name
		where has_function_privilege($2, format('public.%I()', name), 'execute') order by 1`, keptValuesTriggerFunctions, role); len(open) != 0 {
		t.Errorf("a role other than the owner may execute the trigger functions %q, want none", open)
	}

	readerSQL(t, tx, "set local role "+role)
	for _, write := range []string{
		`insert into events (issue_key, seq, type, actor, payload, notify)
			values ('ACTFILL-1', 1, 'comment.created', '{"kind":"session","id":"ses-writer"}', '{}', false)`,
		`insert into asks (issue_key, author, question) values ('ACTFILL-1', '{"kind":"session","id":"ses-writer"}', 'Proceed?')`,
		`update issues set closed_at = now() where key = 'ACTFILL-1'`,
		`insert into messages (target, author, body) values ('session:ses-writer', '{"kind":"user","id":"alice"}', 'Start.')`,
		`insert into messages (target, author, body, in_reply_to)
			select target, '{"kind":"session","id":"ses-writer"}', 'Done.', id from messages`,
		`insert into user_agent_reply_read (login, session_id, reply_id)
			select 'alice', 'ses-writer', id from messages where in_reply_to is not null`,
		`insert into user_agent_read (login, session_id, read_through) values ('alice', 'ses-writer', now())`,
		`insert into user_agent_state (login, session_id, cleared_before) values ('alice', 'ses-writer', now())`,
		`insert into route_roster (answered, sessions, sent_at, expires_at)
			values (true, '[{"session_id":"ses-writer","last_seen":1}]', now(), now() + interval '1 minute')`,
		`set constraints all immediate`,
		`delete from route_roster`,
		`truncate events, asks, messages, user_agent_read cascade`,
	} {
		readerSQL(t, tx, write)
	}
	readerSQL(t, tx, "reset role")

	if uncounted != nil {
		testdb.SkipOutsideCI(t, "the test database's login, %s, may not set track_functions: %v", conn.Config().User, uncounted)
	}
	if fired := names(`select funcname::text from pg_stat_xact_user_functions
		where schemaname = 'public' and funcname::text = any($1) and calls > 0 order by 1`, keptValuesTriggerFunctions); !slices.Equal(fired, keptValuesTriggerFunctions) {
		t.Errorf("the writer's statements fired the trigger functions %q, want %q", fired, keptValuesTriggerFunctions)
	}
}
