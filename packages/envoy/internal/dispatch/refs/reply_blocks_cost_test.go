package refs

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const replyBlockPosts = `
	with post as (
		select kind, md5(kind || g)::uuid as id, null::uuid as parent, null::uuid as ask, null::text as quoted,
		       now() - interval '60 days' + interval '59 days' * g / $4::int as at
		from unnest($1::text[]) kind cross join generate_series($2::int, $3::int) g
	)`

const replyBlockReplies = `
	with post as (
		select case owner when 'message' then 'message' else 'comment' end as kind, md5('reply' || owner || g)::uuid as id,
		       case when owner <> 'ask' then md5(owner || '1')::uuid end as parent, case when owner = 'ask' then md5('ask1')::uuid end as ask,
		       owner || '/' || md5(owner || g)::uuid || '#b1' as quoted, now() - interval '50 days' as at
		from unnest($1::text[]) owner cross join generate_series(1, $2::int) g
	)`

const replyBlockWrites = `, author(actor) as (
		values ('{"kind":"user","id":"alice"}'::jsonb)
	), commented as (
		insert into comments (id, issue_key, author, body, created_at, reply_to, ask_id, replies_to_block)
		select id, 'RBLOCK-1', actor, 'A post.', at, parent, ask, quoted from post, author where kind = 'comment'
	), asked as (
		insert into asks (id, issue_key, author, question, created_at)
		select id, 'RBLOCK-1', actor, 'A question?', at from post, author where kind = 'ask'
	), sent as (
		insert into messages (id, issue_key, author, body, created_at, in_reply_to, replies_to_block)
		select id, 'RBLOCK-1', actor, 'A post.', at, parent, quoted from post, author where kind = 'message'
	), comment_parts as (
		insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
		select id, 'b1', kind || '/' || id || '#b1', 1, 'paragraph', 'sha', 'A post.', 1, at from post where kind = 'comment'
	), ask_parts as (
		insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
		select id, 'b1', kind || '/' || id || '#b1', 1, 'question', 'sha', 'A question?', 1, at from post where kind = 'ask'
	), message_parts as (
		insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
		select id, 'b1', kind || '/' || id || '#b1', 1, 'paragraph', 'sha', 'A post.', at, at from post where kind = 'message'
	), nodes as (
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select kind, id::text, kind, 'project', 'live', at, actor, 0 from post, author
	)
	insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
	select 'RBLOCK-1', (select coalesce(max(seq), 0) from events) + row_number() over (),
	       case kind when 'ask' then 'ask.opened' else kind || '.created' end, actor,
	       jsonb_build_object('id', id, 'body', 'A post.', 'question', 'A question?', 'created_at', at), false, at, at
	from post, author`

func replyBlockExec(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	ctx := context.Background()
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func TestReplyBlocksAtACutReadTheRepliesNamedAndNotTheTable(t *testing.T) {
	t.Parallel()
	const (
		posts, early, replies = 5000, 200, 100
		buffersOfAReply       = 60
	)
	ctx := context.Background()
	database := storetest.Open(t)
	kinds := []string{string(ItemComment), string(ItemAsk), string(ItemMessage)}
	tables := []string{"comments", "asks", "messages", "comment_blocks", "ask_blocks", "message_blocks", "graph_nodes", "events"}
	for _, table := range tables {
		replyBlockExec(t, database, `alter table `+table+` set (autovacuum_enabled = false)`)
	}
	replyBlockExec(t, database, `insert into projects (key, name, default_assignee) values ('RBLOCK', 'RBLOCK', 'alice')`)
	replyBlockExec(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('RBLOCK-1', 'RBLOCK', 1, 'Threads', '{"kind":"user","id":"alice"}', 'U')`)
	replyBlockExec(t, database, replyBlockPosts+replyBlockWrites, kinds, 1, early, posts)
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze`); err != nil {
		t.Fatal(err)
	}
	replyBlockExec(t, database, replyBlockPosts+replyBlockWrites, kinds, early+1, posts, posts)
	replyBlockExec(t, database, replyBlockReplies+replyBlockWrites, kinds, replies)

	cut := asof.CutAt(time.Now().Add(-30 * 24 * time.Hour))
	reader := VisibilityArg(model.Actor{Kind: "user", ID: "alice"})
	measure := func(statistics string) {
		for _, kind := range []ItemKind{ItemComment, ItemAsk, ItemMessage} {
			statement, err := ReplyBlocksStatement(kind)
			if err != nil {
				t.Fatal(err)
			}
			bound, err := asof.Bind(statement, cut)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			if err := database.Pool.QueryRow(ctx, `select array_agg(md5('reply' || $1::text || g)::uuid::text) from generate_series(1, $2::int) g`,
				string(kind), replies).Scan(&ids); err != nil {
				t.Fatal(err)
			}
			plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, bound, []string{`set local statement_timeout = 0`}, ids, reader)
			root := explaintest.Nodes(t, plan)[0]
			if root.Rows != replies {
				t.Fatalf("%s: the blocks of %s replies at the cut are %.0f, want %d", statistics, kind, root.Rows, replies)
			}
			buffers := root.SharedHitBlocks + root.SharedReadBlocks
			t.Logf("%s: the blocks that %d replies name of a %s at the cut take %.0f buffers", statistics, replies, kind, buffers)
			if buffers > replies*buffersOfAReply {
				t.Errorf("%s: the blocks that %d replies name of a %s at the cut take %.0f buffers beside %d other posts, want at most %d:\n%s",
					statistics, replies, kind, buffers, posts, replies*buffersOfAReply, explaintest.Outline(t, plan))
			}
		}
	}
	measure("statistics from before the thread")

	replyBlockExec(t, database, `select pg_clear_relation_stats('public', relname) from pg_class
		where relnamespace = 'public'::regnamespace and relname = any($1::text[])`, tables)
	replyBlockExec(t, database, `delete from pg_statistic where starelid in (
		select oid from pg_class where relnamespace = 'public'::regnamespace and relname = any($1::text[]))`, tables)
	var held int
	if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stats where schemaname = 'public' and tablename = any($1::text[])`, tables).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != 0 {
		t.Fatalf("%d statistics are left of the columns of %v, want none", held, tables)
	}
	measure("no statistics")
}
