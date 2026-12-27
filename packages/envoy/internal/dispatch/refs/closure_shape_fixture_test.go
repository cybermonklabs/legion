package refs

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type referencesShape struct {
	name                                                               string
	documents, documentBlocks, comments, commentBlocks, asks, messages int
	citingComments, citingDocuments, citingDocumentBlocks, nearIssues  int
}

var (
	linkedShape = referencesShape{name: "an issue of the 2nd most 503s' shape", documents: 279, documentBlocks: 37, comments: 2476, commentBlocks: 3,
		asks: 90, messages: 344, citingComments: 8000, citingDocuments: 600, citingDocumentBlocks: 3, nearIssues: 2000}
	linkedTenthShape = referencesShape{name: "a tenth of the issue of the 2nd most 503s' shape", documents: 28, documentBlocks: 37, comments: 248, commentBlocks: 3,
		asks: 9, messages: 34, citingComments: 800, citingDocuments: 60, citingDocumentBlocks: 3, nearIssues: 200}
	blockyShape = referencesShape{name: "an issue of many blocks and few links into them", documents: 200, documentBlocks: 40, comments: 1000, commentBlocks: 4,
		asks: 30, messages: 30, citingComments: 300, citingDocuments: 50, citingDocumentBlocks: 2, nearIssues: 300}
	sparseShape = referencesShape{name: "a sparse issue", documents: 5, documentBlocks: 50, comments: 16, commentBlocks: 3,
		asks: 2, messages: 1, citingComments: 45, citingDocuments: 10, citingDocumentBlocks: 2, nearIssues: 50}
)

const referencesShapeSQL = `
insert into projects (key, name, default_assignee) values ('SHAPE', 'SHAPE', 'alice'), ('NEAR', 'NEAR', 'alice') on conflict do nothing;
insert into issues (key, project_key, number, title, created_by, rank)
  values ('{key}', 'SHAPE', {number}, 'The issue', '{"kind":"user","id":"alice"}', 'U');
insert into issues (key, project_key, number, title, created_by, rank)
  select 'NEAR-' || n, 'NEAR', n, 'Near issue ' || n, '{"kind":"user","id":"alice"}', 'U' from generate_series(1, {near}) n
  on conflict do nothing;
insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
  select md5('{key}-own-doc-' || n)::uuid, '{key}', 'SHAPE', 'd' || n, 'Own document ' || n, 'doc', '{"kind":"user","id":"alice"}'
  from generate_series(1, {docs}) n;
insert into artifact_versions (artifact_id, number, authors)
  select md5('{key}-own-doc-' || n)::uuid, 1, '[{"kind":"user","id":"alice"}]' from generate_series(1, {docs}) n;
insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
  select md5('{key}-own-doc-' || n)::uuid, 'b' || b, '{key}/d' || n || '#b' || b, 'paragraph', 'sha', 'Own block ' || b, 1, now()
  from generate_series(1, {docs}) n cross join generate_series(0, {blocks} - 1) b
  where not (b = 0 and n % 10 = 0);
insert into comments (id, issue_key, author, body)
  select md5('{key}-own-comment-' || n)::uuid, '{key}', '{"kind":"user","id":"alice"}', 'Own comment ' || n || ' cites NEAR-' || (n % {near} + 1)
  from generate_series(1, {comments}) n;
insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at, removed_at)
  select md5('{key}-own-comment-' || n)::uuid, 'b' || b, 'comment/' || md5('{key}-own-comment-' || n)::uuid || '#b' || b,
         case when b = 0 and n % 10 = 0 then null else b end, 'paragraph', 'sha', 'Own comment block', 1, now(),
         case when b = 0 and n % 10 = 0 then now() end
  from generate_series(1, {comments}) n cross join generate_series(0, {cblocks} - 1) b;
insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
  select md5('{key}-own-comment-' || n)::uuid, 'b1', 'comment/' || md5('{key}-own-comment-' || n)::uuid || '#b1', 'issue', 'NEAR-' || (n % {near} + 1), 'mentions'
  from generate_series(1, {comments}) n;
insert into refs (from_kind, from_id, to_kind, to_id, kind)
  select 'comment', md5('{key}-own-comment-' || n)::uuid::text, 'issue', 'NEAR-' || (n % {near} + 1), 'mentions' from generate_series(1, {comments}) n;
insert into asks (id, issue_key, author, question)
  select md5('{key}-own-ask-' || n)::uuid, '{key}', '{"kind":"user","id":"alice"}', 'Own ask ' || n from generate_series(1, {asks}) n;
insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
  select md5('{key}-own-ask-' || n)::uuid, 'p' || b, 'ask/' || md5('{key}-own-ask-' || n)::uuid || '#p' || b, b, 'question', 'sha', 'Own ask part', 1, now()
  from generate_series(1, {asks}) n cross join generate_series(0, 3) b;
insert into messages (id, issue_key, author, body)
  select md5('{key}-own-message-' || n)::uuid, '{key}', '{"kind":"user","id":"alice"}', 'Own message ' || n from generate_series(1, {messages}) n;
insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
  select md5('{key}-own-message-' || n)::uuid, 'b' || b, 'message/' || md5('{key}-own-message-' || n)::uuid || '#b' || b, b, 'paragraph', 'sha', 'Own message block', now(), now()
  from generate_series(1, {messages}) n cross join generate_series(0, 1) b;
insert into comments (id, issue_key, author, body)
  select md5('{key}-citing-comment-' || n)::uuid, 'NEAR-' || (n % {near} + 1), '{"kind":"user","id":"bob"}', 'Citing comment ' || n || ' of {key}'
  from generate_series(1, {citers}) n;
insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
  select md5('{key}-citing-comment-' || n)::uuid, 'b' || b, 'comment/' || md5('{key}-citing-comment-' || n)::uuid || '#b' || b, b, 'paragraph', 'sha', 'Citing block', 1, now()
  from generate_series(1, {citers}) n cross join generate_series(0, 1) b;
insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
  select md5('{key}-citing-comment-' || n)::uuid, 'b0', 'comment/' || md5('{key}-citing-comment-' || n)::uuid || '#b0', 'issue', '{key}', 'mentions'
  from generate_series(1, {citers}) n
  union all
  select md5('{key}-citing-comment-' || n)::uuid, 'b1', 'comment/' || md5('{key}-citing-comment-' || n)::uuid || '#b1', 'comment_block',
         'comment/' || md5('{key}-own-comment-' || (n % {comments} + 1))::uuid || '#b' || (n % {cblocks}), 'mentions'
  from generate_series(1, {citers}) n where n % 3 = 0
  union all
  select md5('{key}-citing-comment-' || n)::uuid, 'b1', 'comment/' || md5('{key}-citing-comment-' || n)::uuid || '#b1', 'ask_block',
         'ask/' || md5('{key}-own-ask-' || (n % greatest({asks}, 1) + 1))::uuid || '#p' || (n % 4), 'mentions'
  from generate_series(1, {citers}) n where n % 5 = 0 and {asks} > 0
  union all
  select md5('{key}-citing-comment-' || n)::uuid, 'b1', 'comment/' || md5('{key}-citing-comment-' || n)::uuid || '#b1', 'message_block',
         'message/' || md5('{key}-own-message-' || (n % greatest({messages}, 1) + 1))::uuid || '#b' || (n % 2), 'mentions'
  from generate_series(1, {citers}) n where n % 7 = 0 and {messages} > 0
  union all
  select md5('{key}-citing-comment-' || n)::uuid, 'b1', 'comment/' || md5('{key}-citing-comment-' || n)::uuid || '#b1', 'artifact',
         '{key}/d' || (n % {docs} + 1), 'mentions'
  from generate_series(1, {citers}) n where n % 11 = 0
  union all
  select md5('{key}-citing-comment-' || n)::uuid, 'b0', 'comment/' || md5('{key}-citing-comment-' || n)::uuid || '#b0', 'comment_block',
         'comment/' || md5('{key}-own-comment-' || (10 * (n % greatest({comments} / 10, 1) + 1)))::uuid || '#b0', 'mentions'
  from generate_series(1, {citers}) n where n % 13 = 0 and {comments} >= 10;
insert into refs (from_kind, from_id, to_kind, to_id, kind)
  select 'comment', md5('{key}-citing-comment-' || n)::uuid::text, 'issue', '{key}', 'mentions' from generate_series(1, {citers}) n;
insert into messages (id, issue_key, author, body)
  select md5('{key}-citing-message-' || n)::uuid, 'NEAR-' || (n % {near} + 1), '{"kind":"user","id":"bob"}', 'Citing message ' || n || ' of {key}'
  from generate_series(1, {citers} / 40) n;
insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
  select md5('{key}-citing-message-' || n)::uuid, 'b0', 'message/' || md5('{key}-citing-message-' || n)::uuid || '#b0', 0, 'paragraph', 'sha', 'Citing message block', now(), now()
  from generate_series(1, {citers} / 40) n;
insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind)
  select md5('{key}-citing-message-' || n)::uuid, 'b0', 'message/' || md5('{key}-citing-message-' || n)::uuid || '#b0', 'issue', '{key}', 'mentions'
  from generate_series(1, {citers} / 40) n;
insert into refs (from_kind, from_id, to_kind, to_id, kind)
  select 'message', md5('{key}-citing-message-' || n)::uuid::text, 'issue', '{key}', 'mentions' from generate_series(1, {citers} / 40) n;
insert into asks (id, issue_key, author, question)
  select md5('{key}-citing-ask-' || n)::uuid, 'NEAR-' || (n % {near} + 1), '{"kind":"user","id":"bob"}', 'Citing ask ' || n || ' of {key}'
  from generate_series(1, {citers} / 60) n;
insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
  select md5('{key}-citing-ask-' || n)::uuid, 'p0', 'ask/' || md5('{key}-citing-ask-' || n)::uuid || '#p0', 0, 'question', 'sha', 'Citing ask part', 1, now()
  from generate_series(1, {citers} / 60) n;
insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id, kind)
  select md5('{key}-citing-ask-' || n)::uuid, 'p0', 'ask/' || md5('{key}-citing-ask-' || n)::uuid || '#p0', 'issue', '{key}', 'mentions'
  from generate_series(1, {citers} / 60) n;
insert into refs (from_kind, from_id, to_kind, to_id, kind)
  select 'ask', md5('{key}-citing-ask-' || n)::uuid::text, 'issue', '{key}', 'mentions' from generate_series(1, {citers} / 60) n;
insert into comments (id, issue_key, author, body)
  select md5('{key}-background-comment-' || n)::uuid, 'NEAR-' || (n % {near} + 1), '{"kind":"user","id":"bob"}', 'Background comment ' || n
  from generate_series(1, 5000) n;
insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
  select md5('{key}-background-comment-' || n)::uuid, 'b' || b, 'comment/' || md5('{key}-background-comment-' || n)::uuid || '#b' || b, b, 'paragraph', 'sha', 'Background block', 1, now()
  from generate_series(1, 5000) n cross join generate_series(0, 2) b;
insert into messages (id, issue_key, author, body)
  select md5('{key}-background-message-' || n)::uuid, 'NEAR-' || (n % {near} + 1), '{"kind":"user","id":"bob"}', 'Background message ' || n
  from generate_series(1, 5000) n;
insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
  select md5('{key}-background-message-' || n)::uuid, 'b' || b, 'message/' || md5('{key}-background-message-' || n)::uuid || '#b' || b, b, 'paragraph', 'sha', 'Background block', now(), now()
  from generate_series(1, 5000) n cross join generate_series(0, 1) b;
insert into asks (id, issue_key, author, question)
  select md5('{key}-background-ask-' || n)::uuid, 'NEAR-' || (n % {near} + 1), '{"kind":"user","id":"bob"}', 'Background ask ' || n
  from generate_series(1, 2500) n;
insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
  select md5('{key}-background-ask-' || n)::uuid, 'p' || b, 'ask/' || md5('{key}-background-ask-' || n)::uuid || '#p' || b, b, 'question', 'sha', 'Background part', 1, now()
  from generate_series(1, 2500) n cross join generate_series(0, 3) b;
insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
  select md5('{key}-citing-doc-' || n)::uuid, 'NEAR-' || (n % {near} + 1), 'NEAR', '{key}-cite' || n, 'Citing document ' || n, 'doc', '{"kind":"user","id":"bob"}'
  from generate_series(1, {citedocs}) n;
insert into artifact_versions (artifact_id, number, authors)
  select md5('{key}-citing-doc-' || n)::uuid, 1, '[{"kind":"user","id":"bob"}]' from generate_series(1, {citedocs}) n;
insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
  select md5('{key}-citing-doc-' || n)::uuid, 'c' || b, 'NEAR-' || (n % {near} + 1) || '/{key}-cite' || n || '#c' || b, 'paragraph', 'sha', 'Citing document block', 1, now()
  from generate_series(1, {citedocs}) n cross join generate_series(0, {citeblocks} - 1) b;
insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
  select md5('{key}-citing-doc-' || n)::uuid, 'c' || b, 'NEAR-' || (n % {near} + 1) || '/{key}-cite' || n || '#c' || b, 'block',
         '{key}/d' || ((n * {citeblocks} + b) % {docs} + 1) || '#b' || ((n + b) % {blocks}), 'mentions', 1
  from generate_series(1, {citedocs}) n cross join generate_series(0, {citeblocks} - 1) b;
insert into refs (from_kind, from_id, to_kind, to_id, kind)
  select 'artifact', md5('{key}-citing-doc-' || n)::uuid::text, 'issue', '{key}', 'mentions' from generate_series(1, {citedocs}) n
  union all
  select 'artifact', md5('{key}-citing-doc-' || n)::uuid::text, 'artifact', '{key}/d' || (n % {docs} + 1), 'mentions' from generate_series(1, {citedocs}) n;
insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
  select md5('{key}-own-doc-' || n)::uuid, 'b1', '{key}/d' || n || '#b1', 'artifact', 'NEAR-' || ((n % greatest({citedocs}, 1) + 1) % {near} + 1) || '/{key}-cite' || (n % greatest({citedocs}, 1) + 1), 'mentions', 1
  from generate_series(1, {docs}) n where {citedocs} > 0 and {blocks} > 1;
insert into refs (from_kind, from_id, to_kind, to_id, kind)
  select 'artifact', md5('{key}-own-doc-' || n)::uuid::text, 'artifact', 'NEAR-' || ((n % greatest({citedocs}, 1) + 1) % {near} + 1) || '/{key}-cite' || (n % greatest({citedocs}, 1) + 1), 'mentions'
  from generate_series(1, {docs}) n where {citedocs} > 0;
insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
  select 'comment_block', 'comment/' || md5('{key}-own-comment-' || n)::uuid || '#b1', 'paragraph', 'author', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0
  from generate_series(17, {comments}, 17) n where {cblocks} > 1
  union all
  select 'comment', md5('{key}-citing-comment-' || n)::uuid::text, 'comment', 'author', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0
  from generate_series(19, {citers}, 19) n
  union all
  select 'block', 'NEAR-' || (n % {near} + 1) || '/{key}-cite' || n || '#c0', 'paragraph', 'author', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0
  from generate_series(23, {citedocs}, 23) n
  union all
  select 'artifact', '{key}/d' || n, 'doc', 'author', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0
  from generate_series(29, {docs}, 29) n
  union all
  select 'message', md5('{key}-citing-message-' || n)::uuid::text, 'message', 'author', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0
  from generate_series(1, {citers} / 40, 2) n
  union all
  select 'ask', md5('{key}-citing-ask-' || n)::uuid::text, 'ask', 'author', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0
  from generate_series(1, {citers} / 60, 2) n
  union all
  select 'issue', 'NEAR-' || n, 'issue', 'author', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0
  from generate_series(4, {near}, 5) n;
`

var referencesShapeTables = []string{
	"issues", "document_blocks", "block_refs", "refs", "graph_nodes",
	"comments", "comment_blocks", "comment_block_refs",
	"messages", "message_blocks", "message_block_refs",
	"asks", "ask_blocks", "ask_block_refs",
}

func seedReferencesShape(t *testing.T, pool *store.Pool, key string, number int, shape referencesShape) {
	t.Helper()
	ctx := context.Background()
	sql := strings.NewReplacer(
		"{key}", key, "{number}", strconv.Itoa(number), "{near}", strconv.Itoa(shape.nearIssues),
		"{docs}", strconv.Itoa(shape.documents), "{blocks}", strconv.Itoa(shape.documentBlocks),
		"{comments}", strconv.Itoa(shape.comments), "{cblocks}", strconv.Itoa(shape.commentBlocks),
		"{asks}", strconv.Itoa(shape.asks), "{messages}", strconv.Itoa(shape.messages),
		"{citers}", strconv.Itoa(shape.citingComments), "{citedocs}", strconv.Itoa(shape.citingDocuments),
		"{citeblocks}", strconv.Itoa(shape.citingDocumentBlocks),
	).Replace(referencesShapeSQL)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed of %s: %v", shape.name, err)
	}
	defer tx.Rollback(ctx)
	setUserTriggers(t, tx, false, referencesShapeTables...)
	for statement := range strings.SplitSeq(sql, ";\n") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("seed %s: %v\n%s", shape.name, err, statement)
		}
	}
	setUserTriggers(t, tx, true, referencesShapeTables...)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed of %s: %v", shape.name, err)
	}
	if _, err := pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the seed of %s: %v", shape.name, err)
	}
}

func linksIntoOwnContent(t *testing.T, pool *store.Pool, key string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `
		with own (id) as (
			select $1::text
			union all select a.ref_key from artifacts a where a.issue_key = $1
			union all select c.id::text from comments c where c.issue_key = $1
			union all select m.id::text from messages m where m.issue_key = $1
			union all select k.id::text from asks k where k.issue_key = $1
		), owners (prefix) as (
			select a.ref_key from artifacts a where a.issue_key = $1
			union all select 'comment/' || c.id::text from comments c where c.issue_key = $1
			union all select 'message/' || m.id::text from messages m where m.issue_key = $1
			union all select 'ask/' || k.id::text from asks k where k.issue_key = $1
		), links (to_kind, to_id) as (
			select to_kind, to_id from refs
			union all select to_kind, to_id from block_refs
			union all select to_kind, to_id from comment_block_refs
			union all select to_kind, to_id from message_block_refs
			union all select to_kind, to_id from ask_block_refs
		)
		select count(*) from links l
		where (l.to_kind not in `+blockNodeKinds+` and l.to_id in (select id from own))
		   or (l.to_kind in `+blockNodeKinds+` and split_part(l.to_id, '#', 1) in (select prefix from owners))
	`, key).Scan(&count); err != nil {
		t.Fatalf("count the links into %s and its own content: %v", key, err)
	}
	return count
}
