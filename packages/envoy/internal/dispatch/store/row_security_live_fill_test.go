package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestLiveFillRepairsVerifiedMessagesWithTheirEventsAndThreads(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	event := seedLiveNote(t, database)
	const message = "60606060-6060-4060-8060-606060606060"
	changeRow(t, database, `insert into messages (id, issue_key, author, body)
		values ($1, 'HOME-1', '{"kind":"system","id":"outbox"}', 'earlier summary')`, message)
	changeRow(t, database, `insert into events (issue_key, type, actor, payload, notify, seq)
		values ('HOME-1', 'message.created', '{"kind":"system","id":"outbox"}', jsonb_build_object('id', $1::text), false, 2)`, message)
	changeRow(t, database, `update outbox_role_undelivered_notes set message_id = $2, posted_at = now() where event_id = $1`, event, message)
	changeRow(t, database, `insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through)
		values ('carol', $1, 'message', 'HOME', 'HOME-1', now())`, message)
	changeRow(t, database, `insert into messages (issue_key, author, body) values ('HOME-1', '{"kind":"user","id":"carol"}', 'ordinary positive control')`)
	var ordinaryBefore string
	if err := database.Pool.QueryRow(ctx, `select to_jsonb(t)::text from messages t where body = 'ordinary positive control'`).Scan(&ordinaryBefore); err != nil {
		t.Fatal(err)
	}
	if err := database.FillKeys(ctx, discardLog); err != nil {
		t.Fatal(err)
	}
	var role string
	var ids []int64
	if err := database.Pool.QueryRow(ctx, `select undelivered_role, undelivered_event_ids from messages where id = $1`, message).Scan(&role, &ids); err != nil || role != "reviewer" || !slices.Equal(ids, []int64{event}) {
		t.Fatalf("filled identity role=%s ids=%v (%v)", role, ids, err)
	}
	for _, query := range []string{
		`select target_project_keys from messages where id = '` + message + `'`,
		`select target_project_keys from events where type = 'message.created'`,
		`select target_project_keys from user_threads where thread_id = '` + message + `'`,
	} {
		var projects []string
		if err := database.Pool.QueryRow(ctx, query).Scan(&projects); err != nil || !slices.Equal(projects, []string{"HOME", "SOURCE"}) {
			t.Fatalf("%s: projects=%v (%v), want [HOME SOURCE]", query, projects, err)
		}
	}
	var ordinaryAfter string
	if err := database.Pool.QueryRow(ctx, `select to_jsonb(t)::text from messages t where body = 'ordinary positive control'`).Scan(&ordinaryAfter); err != nil || ordinaryAfter != ordinaryBefore {
		t.Fatalf("ordinary row changed across live fill (%v)\nbefore %s\nafter %s", err, ordinaryBefore, ordinaryAfter)
	}
}

type liveRows struct {
	database *Store
	events   int
}

func (r *liveRows) event(t *testing.T, kind string, payload map[string]any) (id int64) {
	t.Helper()
	r.events++
	if err := r.database.Pool.QueryRow(t.Context(), `insert into events (issue_key, type, actor, payload, notify, seq)
		values ('HOME-1', $1, '{"kind":"user","id":"carol"}', $2, false, $3) returning id`, kind, payload, r.events).Scan(&id); err != nil {
		t.Fatalf("store the event %s of %v: %v", kind, payload, err)
	}
	return id
}

func (r *liveRows) message(t *testing.T, quoted string) (delivered int64) {
	t.Helper()
	var id string
	if err := r.database.Pool.QueryRow(t.Context(), `insert into messages (issue_key, author, target, body, in_reply_to, replies_to_quote)
		values ('HOME-1', '{"kind":"user","id":"carol"}', 'session:recipient', 'words', nullif($1, '')::uuid, nullif($1, '')) returning id::text`, quoted).Scan(&id); err != nil {
		t.Fatalf("store a message that quotes %q: %v", quoted, err)
	}
	changeRow(t, r.database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'btw', 'recipient', 'sent')`, id)
	r.event(t, "message.created", map[string]any{"id": id})
	return r.event(t, "message.delivery", map[string]any{"message_id": id, "attempt": 1})
}

func (r *liveRows) summary(t *testing.T, source int64) (id string, created int64) {
	t.Helper()
	r.event(t, "role.undelivered", map[string]any{"event_id": source, "role": "reviewer"})
	changeRow(t, r.database, `insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		select id, 'reviewer', issue_key, type, 1, 'expired', now() from events where id = $1`, source)
	if err := r.database.Pool.QueryRow(t.Context(), `insert into messages (issue_key, author, body, undelivered_role, undelivered_event_ids)
		values ('HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'summary', 'reviewer', array[$1::bigint]) returning id::text`, source).Scan(&id); err != nil {
		t.Fatalf("store the summary of event %d: %v", source, err)
	}
	changeRow(t, r.database, `update outbox_role_undelivered_notes set message_id = $2, posted_at = now() where event_id = $1`, source, id)
	return id, r.event(t, "message.created", map[string]any{"id": id})
}

func TestLiveFillKeysEveryRowStoredBesideItsSource(t *testing.T) {
	t.Parallel()
	posts := []string{"messages", "message_deliveries", "events"}
	noted := append(slices.Clone(posts), "outbox_role_undelivered_notes")
	for _, stored := range []struct {
		name   string
		tables []string
		rows   func(t *testing.T, r *liveRows, quoted string)
	}{
		{"a message", posts, func(t *testing.T, r *liveRows, quoted string) {
			r.message(t, quoted)
		}},
		{"a reply that quotes a summary", noted, func(t *testing.T, r *liveRows, quoted string) {
			summary, _ := r.summary(t, r.message(t, quoted))
			r.message(t, summary)
		}},
		{"summaries of summaries", noted, func(t *testing.T, r *liveRows, quoted string) {
			_, created := r.summary(t, r.message(t, quoted))
			for range 2 {
				summary, _ := r.summary(t, created)
				_, created = r.summary(t, r.message(t, summary))
			}
		}},
	} {
		for _, projects := range []string{"one project", "two projects"} {
			t.Run(stored.name+" of "+projects, func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				quoted := ""
				for _, project := range []string{"HOME", "SOURCE"} {
					plant(t, database, "projects", map[string]any{"key": project})
					plant(t, database, "issues", map[string]any{"key": project + "-1", "project_key": project})
				}
				if projects == "two projects" {
					quoted = "75757575-7575-4575-8575-757575757575"
					changeRow(t, database, `insert into messages (id, issue_key, author, body) values ($1, 'SOURCE-1', '{"kind":"user","id":"carol"}', 'quoted')`, quoted)
				}
				stored.rows(t, &liveRows{database: database}, quoted)
				requireRowSecurityExpectedKeys(t, database, stored.tables)
				written := rowSecurityKeyRows(t, database, stored.tables)

				stripRowSecurityProtection(t, database, stored.tables)
				if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(t.Context(), `set local session_replication_role = replica;
						update messages set undelivered_role = null, undelivered_event_ids = null;
						delete from live_undelivered_marks_owed`)
					return err
				}); err != nil {
					t.Fatalf("leave the summaries as an earlier build stored them: %v", err)
				}
				fillRowSecurityKeys(t, database)

				requireRowSecurityExpectedKeys(t, database, stored.tables)
				filled := rowSecurityKeyRows(t, database, stored.tables)
				for _, table := range stored.tables {
					if filled[table] != written[table] {
						t.Errorf("the fill gives the rows of %s other keys than their writes did\nwritten: %s\nfilled: %s", table, written[table], filled[table])
					}
				}
			})
		}
	}
}

func TestLiveFillDoesNotInventMarkerlessSummaryIdentity(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	seedLiveNote(t, database)
	const summary = "90909090-9090-4090-8090-909090909090"
	changeRow(t, database, `insert into messages (id, issue_key, author, body)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'unassociated summary')`, summary)
	changeRow(t, database, `insert into messages (issue_key, author, body)
		values ('HOME-1', '{"kind":"user","id":"carol"}', 'ordinary positive control')`)
	metadata := rowSecurityMetadataOf(t, "messages")
	check := func(stage string) {
		t.Helper()
		var absent, pending, complete bool
		if err := database.Pool.QueryRow(ctx, `select undelivered_role is null and undelivered_event_ids is null,
			target_project_keys is null, (`+metadata.Complete+`) is true from messages where id = $1`, summary).
			Scan(&absent, &pending, &complete); err != nil || !absent || !pending || complete {
			t.Errorf("%s: unresolved identity absent=%t pending=%t complete=%t (%v)", stage, absent, pending, complete, err)
		}
		for _, viewer := range []struct {
			open string
			want int
		}{{"true", 1}, {"false", 0}} {
			err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_person', 'carol', true),
					set_config('dispatch.viewer_open', $1, true), set_config('dispatch.viewer_sees', 'HOME', true)`, viewer.open); err != nil {
					return err
				}
				var hidden, ordinary int
				if err := tx.QueryRow(ctx, `select count(*) filter (where id = $1),
					count(*) filter (where body = 'ordinary positive control') from messages`, summary).Scan(&hidden, &ordinary); err != nil {
					return err
				}
				if hidden != viewer.want || ordinary != 1 {
					t.Errorf("%s: full=%s reads unresolved=%d ordinary=%d, want %d and 1", stage, viewer.open, hidden, ordinary, viewer.want)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	check("inserted by an earlier build")
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update messages set target_project_keys = '{}', copied_project_keys = '{}',
			target_owner_required = false, target_parties = '{}' where id = $1`, summary)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var staleComplete bool
	if err := database.Pool.QueryRow(ctx, `select (`+metadata.Complete+`) is true from messages where id = $1`, summary).
		Scan(&staleComplete); err != nil || staleComplete {
		t.Fatalf("pre-fill stored empty targets certified unresolved provenance: complete=%t (%v)", staleComplete, err)
	}
	if err := database.FillKeys(ctx, discardLog); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return RefreshCopiedRowSecurity(ctx, tx, "messages", "t.id = $1::uuid", summary)
	}); err != nil {
		t.Fatal(err)
	}
	check("after fill and refresh")
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `alter table messages add constraint unresolved_summary_complete check (`+metadata.Complete+`) not valid`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `alter table messages validate constraint unresolved_summary_complete`)
		return err
	})
	var violation *pgconn.PgError
	if !errors.As(err, &violation) || violation.Code != "23514" {
		t.Fatalf("validated completeness accepted an unresolved summary: %v", err)
	}
}

func TestRefreshCopiedRowSecurityKeepsUnknownSourcePending(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	const source = "70707070-7070-4070-8070-707070707070"
	const reply = "80808080-8080-4080-8080-808080808080"
	plant(t, database, "messages", map[string]any{"id": source, "target": "person:dave", "author": map[string]any{"kind": "user", "id": "carol"}, "body": "unfilled source"})
	changeRow(t, database, `insert into messages (id, author, target, body, in_reply_to, replies_to_quote)
		values ($1, '{"kind":"user","id":"carol"}', 'person:dave', 'copy of pending source', $2, 'source')`, reply, source)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return RefreshCopiedRowSecurity(ctx, tx, "messages", "t.id = $1::uuid", reply)
	}); err != nil {
		t.Fatal(err)
	}
	var pending bool
	if err := database.Pool.QueryRow(ctx, `select target_project_keys is null and array_position(copied_project_keys, null) is not null
		from messages where id = $1`, reply).Scan(&pending); err != nil || !pending {
		t.Fatalf("unknown source became empty protection: pending=%t (%v)", pending, err)
	}
}

func TestUndeliveredIdentityFillTakesOwnerBeforeMessage(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	event := seedLiveNote(t, database)
	const message = "74747474-7474-4474-8474-747474747474"
	changeRow(t, database, `insert into messages (id, issue_key, author, body)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'summary')`, message)
	changeRow(t, database, `update outbox_role_undelivered_notes set message_id = $2, posted_at = now() where event_id = $1`, event, message)
	var fill keyFill
	for _, candidate := range liveRowSecurityKeyFills(nil) {
		if candidate.progress == "messages_undelivered_identities" {
			fill = candidate
		}
	}
	if fill.table == "" {
		t.Fatal("the live identity fill is absent")
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if err := LockOwner(ctx, holder, IssueOwner("HOME-1")); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- database.fillTable(ctx, discardLog, RowSecurityClasses, fill)
	}()
	defer func() {
		cancel()
		_ = holder.Rollback(context.Background())
		if done != nil {
			testwait.ReceiveInCleanup(t, "the identity fill to stop", done)
		}
	}()
	testwait.UntilBeforeAnswer(t, "the identity fill to wait on its owner", "the identity fill", done, func() (bool, bool) {
		var waiting bool
		if err := holder.QueryRow(ctx, `select exists (select from pg_locks
			where locktype = 'advisory' and not granted and pg_backend_pid() = any(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	if _, err := holder.Exec(ctx, `select id from messages where id = $1 for no key update nowait`, message); err != nil {
		t.Fatalf("identity fill locked its message before its owner: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the identity fill to finish", done); err != nil {
		t.Fatal(err)
	}
	done = nil
	var role string
	var ids []int64
	if err := database.Pool.QueryRow(ctx, `select undelivered_role, undelivered_event_ids from messages where id = $1`, message).
		Scan(&role, &ids); err != nil || role != "reviewer" || !slices.Equal(ids, []int64{event}) {
		t.Fatalf("owner-guarded identity role=%q ids=%v (%v), want reviewer and its source", role, ids, err)
	}
	if record := readKeyFill(t, database, fill.progress); !record.done || record.filled != 1 {
		t.Fatalf("identity fill progress %+v, want one committed repair and done", record)
	}
}
