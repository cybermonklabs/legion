package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRefreshCopiedRowSecurityRetainsEverySourceProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, project := range []string{"HOME", "ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "HOME-1", "project_key": "HOME"})
	const source = "10101010-1010-4010-8010-101010101010"
	const reply = "20202020-2020-4020-8020-202020202020"
	changeRow(t, database, `insert into messages (id, author, target, body) values ($1, '{"kind":"user","id":"carol","project":"ALPHA"}', 'person:dave', 'source')`, source)
	changeRow(t, database, `insert into messages (id, issue_key, author, body, in_reply_to, replies_to_quote)
		values ($1, 'HOME-1', '{"kind":"user","id":"carol"}', 'copied source', $2, 'source')`, reply, source)
	changeRow(t, database, `update messages set author = '{"kind":"user","id":"carol","project":"BETA"}' where id = $1`, source)
	refresh := func() {
		t.Helper()
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return RefreshCopiedRowSecurity(ctx, tx, "messages", "t.id = $1::uuid", reply)
		}); err != nil {
			t.Fatal(err)
		}
	}
	refresh()
	refresh()
	var targets []string
	if err := database.Pool.QueryRow(ctx, `select target_project_keys from messages where id = $1`, reply).Scan(&targets); err != nil || !slices.Equal(targets, []string{"ALPHA", "BETA"}) {
		t.Fatalf("refreshed projects = %v (%v), want [ALPHA BETA]", targets, err)
	}
}

func TestRefreshCopiedRowSecurityIntersectsHistoricalOwnerParties(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	const source = "30303030-3030-4030-8030-303030303030"
	const reply = "40404040-4040-4040-8040-404040404040"
	changeRow(t, database, `insert into messages (id, author, target, body) values ($1, '{"kind":"user","id":"carol"}', 'person:dave', 'source')`, source)
	changeRow(t, database, `insert into messages (id, author, target, body, in_reply_to, replies_to_quote)
		values ($1, '{"kind":"user","id":"carol"}', 'person:dave', 'copied source', $2, 'source')`, reply, source)
	changeRow(t, database, `update messages set target = 'person:erin' where id = $1`, source)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return RefreshCopiedRowSecurity(ctx, tx, "messages", "t.id = $1::uuid", reply)
	}); err != nil {
		t.Fatal(err)
	}
	var required bool
	var parties []string
	if err := database.Pool.QueryRow(ctx, `select target_owner_required, target_parties from messages where id = $1`, reply).Scan(&required, &parties); err != nil || !required || !slices.Equal(parties, []string{"person:carol"}) {
		t.Fatalf("refreshed owner required=%t parties=%v (%v), want true [person:carol]", required, parties, err)
	}
}

func TestRefreshCopiedRowSecurityLocksMessageBeforeEvent(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for _, project := range []string{"ALPHA", "BETA", "HOME"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	const message = "60606060-6060-4060-8060-606060606060"
	changeRow(t, database, `insert into messages (id, author, target, body, copied_project_keys)
		values ($1, '{"kind":"user","id":"carol"}', 'person:dave', 'copied source', '{ALPHA}')`, message)
	var event int64
	if err := database.Pool.QueryRow(ctx, `insert into events (type, actor, payload, notify, seq)
		values ('message.created', '{"kind":"user","id":"carol","project":"HOME"}',
			jsonb_build_object('id', $1::text), false, 1) returning id`, message).Scan(&event); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update messages
		set copied_project_keys = '{BETA}', copied_reader_people = '{carol}' where id = $1`, message)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, `select id from messages where id = $1 for no key update`, message); err != nil {
		t.Fatal(err)
	}
	connection := lockWaitConnection(t, database.Pool)
	refresherPID := int32(connection.Conn().PgConn().PID())
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- pgx.BeginFunc(ctx, connection, func(tx pgx.Tx) error {
			return RefreshCopiedRowSecurity(ctx, tx, "events", "t.id = $1", event)
		})
	}()
	defer func() {
		cancel()
		_ = holder.Rollback(context.Background())
		if done != nil {
			testwait.ReceiveInCleanup(t, "the event refresh to stop", done)
		}
	}()
	testwait.UntilBeforeAnswer(t, "the event refresh to wait on its copied message", "the event refresh", done, func() (bool, bool) {
		var waiting bool
		if err := holder.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where pid = $1 and wait_event_type = 'Lock' and pg_backend_pid() = any(pg_blocking_pids(pid)))`, refresherPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	probe, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Rollback(context.Background())
	if _, err := probe.Exec(ctx, `select id from events where id = $1 for update nowait`, event); err != nil {
		t.Fatalf("event refresh locked its event before its copied message: %v", err)
	}
	if err := probe.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the event refresh to finish after the message is released", done); err != nil {
		t.Fatal(err)
	}
	done = nil
	var projects, parties, readers []string
	var required bool
	if err := database.Pool.QueryRow(ctx, `select copied_project_keys, copied_owner_required, copied_parties, copied_reader_people
		from events where id = $1`, event).Scan(&projects, &required, &parties, &readers); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(projects, "ALPHA") || !slices.Contains(projects, "BETA") || !required ||
		!slices.Equal(parties, []string{"person:carol"}) || !slices.Equal(readers, []string{"carol"}) {
		t.Fatalf("refreshed event projects=%v owner_required=%t parties=%v readers=%v, want ALPHA and BETA, true, [person:carol], [carol]",
			projects, required, parties, readers)
	}
}

func TestRefreshCopiedRowSecurityRejectsInactiveAndRequestRelations(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, relation := range []string{"missing", "key_fills", "search_records", "messages; delete from messages"} {
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return RefreshCopiedRowSecurity(ctx, tx, relation, "true")
		}); err == nil {
			t.Errorf("accepted refresh of %q", relation)
		}
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			return err
		}
		return RefreshCopiedRowSecurity(ctx, tx, "messages", "false")
	}); err == nil {
		t.Fatal("request role refreshed copied protection")
	}
}
