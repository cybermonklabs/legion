package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ThreadFollow is a session that follows the thread of the root comment Root, or that left it. A zero Since is the time of the
// write.
type ThreadFollow struct {
	Root    string
	Session string
	Follows bool
	Since   time.Time
}

// FollowThreads stores follows as the server does: the event that says who gave the command, the node of the session, and the
// link from the thread's first comment to it, in one transaction. No outbox publishes the events.
func FollowThreads(t testing.TB, database *store.Store, follows ...ThreadFollow) {
	t.Helper()
	ctx := context.Background()
	batch := &pgx.Batch{}
	for _, follow := range follows {
		since := &follow.Since
		if follow.Since.IsZero() {
			since = nil
		}
		batch.Queue(`
			with issue as (
				update issues set last_seq = last_seq + 1 where key = (select issue_key from comments where id = $1) returning last_seq
			), document as (
				update artifacts set last_seq = last_seq + 1 where id = (select artifact_id from comments where id = $1) returning last_seq
			), written as (
				insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, created_at)
				select comment.issue_key, comment.artifact_id, coalesce((select last_seq from issue), (select last_seq from document)),
				       case when $3 then 'thread.follower_added' else 'thread.follower_removed' end, who.actor,
				       jsonb_build_object('comment_id', comment.id, 'session_id', $2::text, 'by', who.actor),
				       false, coalesce($4, clock_timestamp())
				from comments comment
				cross join lateral (select jsonb_build_object('kind', 'session', 'id', $2::text) as actor) who
				where comment.id = $1
				returning id
			), delivered as (
				insert into event_delivery_state (id, published_at) select id, now() from written
			)
			select id from written
		`, follow.Root, follow.Session, follow.Follows, since).QueryRow(func(row pgx.Row) error {
			var event int64
			return row.Scan(&event)
		})
		batch.Queue(`
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select 'session', $1, 'session', 'project', 'live', '{}', created_at, actor, id from events
			where id = (select currval(pg_get_serial_sequence('events', 'id'))) and octet_length($1) <= 1024
			on conflict (kind, id) do nothing
		`, follow.Session)
		batch.Queue(`
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select link.from_kind, link.from_id, link.kind, link.to_kind, link.to_id, event.created_at, event.actor, event.id, link.asserted
			from events event
			cross join lateral (
				values ('session', $2, 'visibility', 'value', 'project', true), ('session', $2, 'state', 'value', 'live', true),
				       ('comment', $1, 'followed_by', 'session', $2, $3)
			) link (from_kind, from_id, kind, to_kind, to_id, asserted)
			where event.id = (select currval(pg_get_serial_sequence('events', 'id')))
			  and (link.kind = 'followed_by' or exists (
				select from graph_nodes node where node.kind = 'session' and node.id = $2 and node.source_event = event.id))
		`, follow.Root, follow.Session, follow.Follows)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error { return tx.SendBatch(ctx, batch).Close() }); err != nil {
		t.Fatalf("store the follows %+v: %v", follows, err)
	}
}
