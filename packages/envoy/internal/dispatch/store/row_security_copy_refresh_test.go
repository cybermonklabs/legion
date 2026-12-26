package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRefreshCopiedRowSecurityRetainsEverySourceProject(t *testing.T) {
	t.Parallel()
	gate := &copiedRefreshOwnerMove{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = gate
	})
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
	plant(t, database, "projects", map[string]any{"key": "GAMMA"})
	plant(t, database, "issues", map[string]any{"key": "GAMMA-1", "project_key": "GAMMA"})
	changeRow(t, database, `update messages set issue_key = 'GAMMA-1' where id = $1`, source)
	for _, owners := range [][]Owner{{IssueOwner("HOME-1")}, {IssueOwner("GAMMA-1")}} {
		var untouched bool
		err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := LockOwners(ctx, tx, owners...); err != nil {
				return err
			}
			before := gate.ownerAttempts
			refused := RefreshCopiedRowSecurityUnderOwners(ctx, tx, owners, "messages", "t.id = $1::uuid", reply)
			if gate.ownerAttempts != before {
				t.Errorf("held-owner refresh attempted %d advisory locks, want none", gate.ownerAttempts-before)
			}
			if err := tx.QueryRow(ctx, `select pg_current_xact_id_if_assigned() is null`).Scan(&untouched); err != nil {
				return errors.Join(refused, err)
			}
			return refused
		})
		if err == nil || !untouched {
			t.Fatalf("refresh with uncovered destination or source owners %v returned %v with no row locked or written=%t, want refusal and true", owners, err, untouched)
		}
		if err := database.Pool.QueryRow(ctx, `select copied_project_keys from messages where id = $1`, reply).Scan(&targets); err != nil || !slices.Equal(targets, []string{"ALPHA", "BETA"}) {
			t.Fatalf("refused held-owner refresh copied projects = %v (%v), want [ALPHA BETA]", targets, err)
		}
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		owners := []Owner{IssueOwner("HOME-1"), IssueOwner("GAMMA-1")}
		if err := LockOwners(ctx, tx, owners...); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select id from messages where id = $1 for no key update`, reply); err != nil {
			return err
		}
		before := gate.ownerAttempts
		err := RefreshCopiedRowSecurityUnderOwners(ctx, tx, owners, "messages", "t.id = $1::uuid", reply)
		if gate.ownerAttempts != before {
			t.Errorf("held-owner refresh attempted %d advisory locks after an item row, want none", gate.ownerAttempts-before)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select target_project_keys from messages where id = $1`, reply).Scan(&targets); err != nil || !slices.Equal(targets, []string{"ALPHA", "BETA", "GAMMA"}) {
		t.Fatalf("held-owner refreshed projects = %v (%v), want [ALPHA BETA GAMMA]", targets, err)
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

func TestRefreshCopiedRowSecurityRefusesBusyOwnersBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, relation := range []string{"messages", "comments", "document-comment", "message_block_state", "comment_block_state", "events"} {
		t.Run(relation, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			ctx := t.Context()
			plant(t, database, "projects", map[string]any{"key": "HOME"})
			plant(t, database, "issues", map[string]any{"key": "HOME-1", "project_key": "HOME"})
			const item = "71717171-7171-4171-8171-717171717171"
			changeRow(t, database, `insert into messages (id, issue_key, author, body)
				values ($1, 'HOME-1', '{"kind":"user","id":"carol"}', 'message')`, item)
			changeRow(t, database, `insert into comments (id, issue_key, author, body)
				values ($1, 'HOME-1', '{"kind":"user","id":"carol"}', 'comment')`, item)
			ownerKey := IssueOwner("HOME-1")
			if relation == "document-comment" {
				const document = "75757575-7575-4575-8575-757575757575"
				changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by)
					values ($1, 'HOME', 'doc', 'Doc', 'doc', '{"kind":"user","id":"carol"}')`, document)
				changeRow(t, database, `update comments set issue_key = null, artifact_id = $2 where id = $1`, item, document)
				ownerKey = ArtifactOwner(document)
				relation = "comments"
			}
			changeRow(t, database, `insert into message_block_state (message_id) values ($1) on conflict do nothing`, item)
			changeRow(t, database, `insert into comment_block_state (comment_id) values ($1) on conflict do nothing`, item)
			changeRow(t, database, `insert into events (type, actor, payload, notify, seq)
				values ('message.created', '{"kind":"user","id":"carol"}', jsonb_build_object('id', $1::text), false, 1)`, item)
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if err := LockOwner(ctx, holder, ownerKey); err != nil {
				t.Fatal(err)
			}
			var untouched bool
			err = pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				refused := RefreshCopiedRowSecurity(ctx, tx, relation, "true")
				if refused == nil {
					return nil
				}
				if err := tx.QueryRow(ctx, `select pg_current_xact_id_if_assigned() is null`).Scan(&untouched); err != nil {
					return errors.Join(refused, err)
				}
				return refused
			})
			if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || !untouched {
				t.Fatalf("refresh under a held item owner returned %v with no row locked or written=%t, want 55P03 and true", err, untouched)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				return RefreshCopiedRowSecurity(ctx, tx, relation, "true")
			}); err != nil {
				t.Fatalf("refresh after the owner was released: %v", err)
			}
		})
	}
}

func TestRefreshCopiedRowSecurityRefusesAnOwnerMoveBeforeItsLocks(t *testing.T) {
	t.Parallel()
	gate := &copiedRefreshOwnerMove{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns = 2
		config.ConnConfig.Tracer = gate
	})
	ctx := t.Context()
	for _, project := range []string{"HOME", "ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "HOME-1", "project_key": "HOME"})
	plant(t, database, "issues", map[string]any{"key": "BETA-1", "project_key": "BETA"})
	const source = "72727272-7272-4272-8272-727272727272"
	const reply = "74747474-7474-4474-8474-747474747474"
	changeRow(t, database, `insert into messages (id, author, target, body) values ($1, '{"kind":"user","id":"carol","project":"ALPHA"}', 'person:dave', 'source')`, source)
	changeRow(t, database, `insert into messages (id, issue_key, author, body, in_reply_to, replies_to_quote)
		values ($1, 'HOME-1', '{"kind":"user","id":"carol"}', 'copied source', $2, 'source')`, reply, source)
	changeRow(t, database, `update messages set author = '{"kind":"user","id":"carol","project":"BETA"}' where id = $1`, source)
	gate.move = func() {
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := LockOwner(ctx, tx, IssueOwner("BETA-1")); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update messages set issue_key = 'BETA-1', target = null where id = $1`, source)
			return err
		}); err != nil {
			t.Error(err)
		}
	}
	refresh := func() error {
		return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return RefreshCopiedRowSecurity(ctx, tx, "messages", "t.id = $1::uuid", reply)
		})
	}
	requireReply := func(stage string, want []string) {
		t.Helper()
		var issue string
		var projects []string
		if err := database.Pool.QueryRow(ctx, `select issue_key, copied_project_keys from messages where id = $1`, reply).Scan(&issue, &projects); err != nil ||
			issue != "HOME-1" || !slices.Equal(projects, want) {
			t.Fatalf("%s: reply on %s copies %v (%v), want HOME-1 and %v", stage, issue, projects, err, want)
		}
	}
	if err := refresh(); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || gate.move != nil {
		t.Fatalf("refresh across an owner move returned %v, move pending=%t, want 55P03 after the move", err, gate.move != nil)
	}
	requireReply("after the refused refresh", []string{"ALPHA"})
	if err := refresh(); err != nil {
		t.Fatalf("refresh under the new owner: %v", err)
	}
	requireReply("after the retried refresh", []string{"ALPHA", "BETA"})
	plant(t, database, "projects", map[string]any{"key": "GAMMA"})
	plant(t, database, "issues", map[string]any{"key": "GAMMA-1", "project_key": "GAMMA"})
	changeRow(t, database, `update messages set issue_key = null, target = 'person:dave' where id = $1`, source)
	gate.beforeRows = true
	gate.move = func() {
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := LockOwner(ctx, tx, IssueOwner("GAMMA-1")); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update messages set issue_key = 'GAMMA-1', target = null where id = $1`, source)
			return err
		}); err != nil {
			t.Error(err)
		}
	}
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		owners := []Owner{IssueOwner("HOME-1")}
		if err := LockOwners(ctx, tx, owners...); err != nil {
			return err
		}
		return RefreshCopiedRowSecurityUnderOwners(ctx, tx, owners, "messages", "t.id = $1::uuid", reply)
	})
	if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || gate.move != nil {
		t.Fatalf("held-owner refresh across a source owner move returned %v, move pending=%t, want 55P03 after the move", err, gate.move != nil)
	}
	requireReply("after the refused held-owner refresh", []string{"ALPHA", "BETA"})
}

type copiedRefreshOwnerMove struct {
	move          func()
	ownerAttempts int
	beforeRows    bool
}

func (g *copiedRefreshOwnerMove) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "public.owner_lock(") {
		g.ownerAttempts++
	}
	if g.move != nil && (!g.beforeRows && strings.Contains(data.SQL, "public.owner_lock('try'") ||
		g.beforeRows && strings.HasPrefix(data.SQL, "select t.ctid::text from ")) {
		move := g.move
		g.move = nil
		move()
	}
	return ctx
}

func (*copiedRefreshOwnerMove) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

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
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return RefreshCopiedRowSecurityUnderOwners(ctx, tx, nil, relation, "true")
		}); err == nil {
			t.Errorf("accepted held-owner refresh of %q", relation)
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
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			return err
		}
		return RefreshCopiedRowSecurityUnderOwners(ctx, tx, nil, "messages", "false")
	}); err == nil {
		t.Fatal("request role refreshed copied protection under owners")
	}
}
