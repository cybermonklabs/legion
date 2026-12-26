package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestLiveFillRepairsVerifiedMessagesAndTheirCopiedEvents(t *testing.T) {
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
		`select target_project_keys, reader_person from messages where id = '` + message + `'`,
		`select target_project_keys, reader_person from events where type = 'message.created'`,
	} {
		var projects []string
		var reader *string
		if err := database.Pool.QueryRow(ctx, query).Scan(&projects, &reader); err != nil || !slices.Equal(projects, []string{"HOME", "SOURCE"}) || reader == nil || *reader != "carol" {
			t.Fatalf("%s: projects=%v reader=%v (%v)", query, projects, reader, err)
		}
	}
	var ordinaryAfter string
	if err := database.Pool.QueryRow(ctx, `select to_jsonb(t)::text from messages t where body = 'ordinary positive control'`).Scan(&ordinaryAfter); err != nil || ordinaryAfter != ordinaryBefore {
		t.Fatalf("ordinary row changed across live fill (%v)\nbefore %s\nafter %s", err, ordinaryBefore, ordinaryAfter)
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

func TestLiveCopiedFillRefusesBusyOwnerWithoutAdvancing(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	event := seedLiveNote(t, database)
	const message = "73737373-7373-4373-8373-737373737373"
	changeRow(t, database, `insert into messages (id, issue_key, author, body, undelivered_role, undelivered_event_ids)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'summary', 'reviewer', array[$2::bigint])`, message, event)
	changeRow(t, database, `update events set copied_project_keys = array_append(copied_project_keys, 'MOVED') where id = $1`, event)
	changeRow(t, database, `update outbox_role_undelivered_notes set copied_project_keys = array_append(copied_project_keys, 'MOVED') where event_id = $1`, event)
	changeRow(t, database, `insert into key_fills (table_name) values ('copied-refresh-owner-test')`)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if err := LockOwner(ctx, holder, IssueOwner("HOME-1")); err != nil {
		t.Fatal(err)
	}
	walk := blockWalk{
		over: "messages",
		load: func(ctx context.Context, tx pgx.Tx) (place blockPlace, err error) {
			err = tx.QueryRow(ctx, `select next_block, stale, done_at is not null from key_fills
				where table_name = 'copied-refresh-owner-test'`).Scan(&place.next, &place.stale, &place.done)
			return place, err
		},
		run: fillUndeliveredCopies("messages"),
		save: func(ctx context.Context, tx pgx.Tx, reached blockPlace) error {
			_, err := tx.Exec(ctx, `update key_fills set next_block = $1, stale = $2,
				done_at = case when $3 then now() end where table_name = 'copied-refresh-owner-test'`,
				reached.next, reached.stale, reached.done)
			return err
		},
	}
	if done, err := database.walkBatch(ctx, walk, keyFillBlocks); done || !ReadSQLState(err).Is("55P03") {
		t.Fatalf("busy-owner batch done=%t error=%v, want unfinished and 55P03", done, err)
	}
	if progress := readKeyFill(t, database, "copied-refresh-owner-test"); progress.next != 0 || progress.filled != 0 || progress.done {
		t.Fatalf("refused copied fill advanced its progress: %+v", progress)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.walkBatch(ctx, walk, keyFillBlocks); err != nil {
		t.Fatalf("copied fill after the owner was released: %v", err)
	}
	var projects []string
	if err := database.Pool.QueryRow(ctx, `select copied_project_keys from messages where id = $1`, message).Scan(&projects); err != nil ||
		!slices.Equal(projects, []string{"HOME", "MOVED", "SOURCE"}) {
		t.Fatalf("released copied fill stored projects=%v (%v), want [HOME MOVED SOURCE]", projects, err)
	}
}
