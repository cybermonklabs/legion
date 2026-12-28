package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func openActivityFillStore(t *testing.T, version int) (*Store, func(what, query string)) {
	t.Helper()
	database := openMigratedTestStore(t, version)
	exec := func(what, query string) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), query); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("seed the project", `insert into projects (key, name, default_assignee) values ('ACTFILL', 'Activity fill', 'alice')`)
	exec("seed the issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('ACTFILL-1', 'ACTFILL', 1, 'Activity fill', '{"kind":"user","id":"alice"}', 'U')`)
	return database, exec
}

const oweActivityFill = `insert into agent_activity_fill default values on conflict (singleton) do update set session_id = ''`

func TestTheAgentActivityFillRemovesRowsOrphanedBetweenTriggerMigrations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, exec := openActivityFillStore(t, 20261223201202)
	exec("open the session's ask before its trigger exists", `insert into asks (issue_key, author, question)
		values ('ACTFILL-1', '{"kind":"session","id":"ses-interrupted-fill"}', 'Proceed?')`)
	exec("write the session's last event", `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('ACTFILL-1', 1, 'comment.created', '{"kind":"session","id":"ses-interrupted-fill"}', '{}', false)`)
	exec("delete the last event while the ask remains", `delete from events where issue_key = 'ACTFILL-1'`)
	exec("delete the last ask before its trigger exists", `delete from asks where issue_key = 'ACTFILL-1'`)
	var asks int
	var noActivity bool
	if err := database.Pool.QueryRow(ctx, `select open_asks, last_activity is null from agent_activity
		where session_id = 'ses-interrupted-fill'`).Scan(&asks, &noActivity); err != nil {
		t.Fatalf("read the row left by the interrupted migration: %v", err)
	}
	if asks != 1 || !noActivity {
		t.Fatalf("interrupted migration kept (%d open asks, no activity %t), want (1, true)", asks, noActivity)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("resume the real migration runner: %v", err)
	}
	if _, err := database.FillAgentProjection(ctx); err != nil {
		t.Fatalf("run the release's projection fill: %v", err)
	}
	var kept, live int
	if err := database.Pool.QueryRow(ctx, `select
		(select count(*) from agent_activity where session_id = 'ses-interrupted-fill'),
		(select count(*) from (
			select actor->>'id' from events where actor->>'kind' = 'session' and actor->>'id' = 'ses-interrupted-fill'
			union
			select a.author->>'id' from asks a left join issues i on i.key = a.issue_key
			where a.author->>'kind' = 'session' and a.author->>'id' = 'ses-interrupted-fill'
			  and a.state = 'open' and (i.key is null or i.closed_at is null)
		) sources)`).Scan(&kept, &live); err != nil {
		t.Fatalf("compare the kept row with its live sources: %v", err)
	}
	if kept != live || live != 0 {
		t.Fatalf("resumed release kept %d activity rows for %d live sessions, want no orphan", kept, live)
	}
	if counted, err := database.FillAgentProjection(ctx); err != nil || counted != 0 {
		t.Fatalf("rerun the completed release fill: counted %d, error %v; want 0 and nil", counted, err)
	}
}

func TestAnAgentActivityFillBatchReadsEventsInProportionToItsSessions(t *testing.T) {
	t.Parallel()
	const size, each = 20, 20
	ctx := t.Context()
	database, exec := openActivityFillStore(t, latestVersion)
	exec("write 20 events for each of 200 sessions", `insert into events (issue_key, seq, type, actor, payload, notify)
		select 'ACTFILL-1', n, 'comment.created', jsonb_build_object('kind', 'session', 'id', 'ses-' || to_char(n % 200, 'FM000')), '{}', false
		from generate_series(1, 4000) n`)
	exec("drop the rows that the triggers kept", `delete from agent_activity`)
	exec("owe the fill every session", oweActivityFill)
	exec("analyze the events", `analyze events`)

	tx, err := connectForTest(t, ctx, database).Begin(ctx)
	if err != nil {
		t.Fatalf("begin the batches: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rowsRead := func() (read int64) {
		t.Helper()
		if err := tx.QueryRow(ctx, `select coalesce(seq_tup_read, 0) + coalesce(idx_tup_fetch, 0)
			from pg_stat_xact_user_tables where relid = 'public.events'::regclass`).Scan(&read); err != nil {
			t.Fatalf("read the transaction's counts of events: %v", err)
		}
		return read
	}
	for _, batch := range []string{"first", "second"} {
		before := rowsRead()
		var taken int
		if err := tx.QueryRow(ctx, `select agent_activity_fill_batch($1)`, size).Scan(&taken); err != nil {
			t.Fatalf("run the %s batch: %v", batch, err)
		}
		if taken != size {
			t.Fatalf("the %s batch took %d sessions, want %d", batch, taken, size)
		}
		if read := rowsRead() - before; read > 3*size {
			t.Errorf("the %s batch read %d events for %d of the 200 sessions with %d each, want at most 3 a session", batch, read, size, each)
		}
	}
}

func TestTheAgentActivityFillCountsEachSessionOnceAtEveryBatchSize(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, exec := openActivityFillStore(t, latestVersion)
	exec("write events of sessions, a person's and one of a session with no id", `insert into events (issue_key, seq, type, actor, payload, notify)
		select 'ACTFILL-1', row_number() over (), 'comment.created', actor::jsonb, '{}', false
		from unnest(array['{"kind":"session","id":"ses-b"}', '{"kind":"session","id":"ses-b"}', '{"kind":"session","id":"ses-b"}',
			'{"kind":"session","id":"SES-B"}', '{"kind":"session","id":"ses_b"}', '{"kind":"session","id":"sesb"}',
			'{"kind":"session","id":"ses-f"}', '{"kind":"session","id":"ses-f"}', '{"kind":"session","id":"ses-h"}',
			'{"kind":"user","id":"ses-person"}', '{"kind":"session"}']) actor`)
	exec("open asks of a session with events and of sessions with none", `insert into asks (issue_key, author, question)
		select 'ACTFILL-1', jsonb_build_object('kind', 'session', 'id', id), 'Proceed?' from unnest(array['ses-a', 'ses-c', 'ses-f', 'ses-z', 'ses-z']) id`)

	read := func(what, query string) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, query)
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return found
	}
	const listed = `
		select actor->>'id' as id from events where actor->>'kind' = 'session' and actor->>'id' is not null
		union select author->>'id' from asks where author->>'kind' = 'session'`
	requireFilled := func(name string, wantSessions int) {
		t.Helper()
		for _, size := range []int{1, 2, 3, wantSessions, wantSessions + 1} {
			exec("drop the rows that the triggers kept", `delete from agent_activity`)
			exec("keep rows that no event and no ask holds", `insert into agent_activity (session_id, open_asks) values ('ses-d', 3), ('ses-zz', 1)`)
			exec("owe the fill every session", oweActivityFill)
			var want []int
			for left := wantSessions; left > 0; left -= size {
				want = append(want, min(left, size))
			}
			want = append(want, 0)
			var batches []int
			for range want {
				var taken int
				if err := database.Pool.QueryRow(ctx, `select agent_activity_fill_batch($1)`, size).Scan(&taken); err != nil {
					t.Fatalf("%s: run batch %d of size %d: %v", name, len(batches)+1, size, err)
				}
				batches = append(batches, taken)
			}
			if !slices.Equal(batches, want) {
				t.Errorf("%s: the batches of size %d took %v sessions, want %v", name, size, batches, want)
			}
			kept := read("the kept rows", `select format('%s %s %s', session_id, open_asks, last_activity) from agent_activity order by session_id`)
			live := read("the live values", `select format('%s %s %s', id, agent_open_asks(id), agent_last_activity(id)) from (`+listed+`) listed order by id`)
			if !slices.Equal(kept, live) {
				t.Errorf("%s: batches of size %d kept %q, want %q", name, size, kept, live)
			}
			if cursors := read("the cursor", `select session_id from agent_activity_fill`); len(cursors) != 0 {
				t.Errorf("%s: the cursor stands at %q after the last batch of size %d, want none", name, cursors, size)
			}
		}
	}
	requireFilled("events, asks and kept rows", 11)
	exec("give a twelfth session an event", `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('ACTFILL-1', 12, 'comment.created', '{"kind":"session","id":"ses-g"}', '{}', false)`)
	requireFilled("a multiple of each batch size", 12)
	exec("delete every event", `delete from events`)
	requireFilled("no event", 6)
}
