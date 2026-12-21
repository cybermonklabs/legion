package refs

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// referencesShape is the shape of an issue whose references read a test holds: its own content,
// the content of other issues that links into it, and those other issues. seedReferencesShape
// writes it.
type referencesShape struct {
	// name says which issue the shape stands for, in a failure.
	name string
	// documents of documentBlocks blocks each, comments of commentBlocks blocks each, asks of four
	// parts each and messages of two blocks each: the issue's own content.
	documents, documentBlocks, comments, commentBlocks, asks, messages int
	// citingComments and citingDocuments, of citingDocumentBlocks blocks each, are the content of
	// nearIssues other issues that links into the issue's.
	citingComments, citingDocuments, citingDocumentBlocks, nearIssues int
}

// The shapes the read is held on. linkedShape is the issue with the 2nd most 503s on production
// on 2026-12-18 (279 documents of 10,307 blocks, 2,476 comments of 7,164 current blocks, 90 asks,
// 344 messages, and 12,377 nodes linking into it, most of them comments that mention it), the
// read's largest answer of the issues measured; blockyShape is an issue whose blocks far outnumber
// the links into its content; sparseShape is a small issue with a handful of links.
var (
	linkedShape = referencesShape{name: "an issue of the 2nd most 503s' shape", documents: 279, documentBlocks: 37, comments: 2476, commentBlocks: 3,
		asks: 90, messages: 344, citingComments: 8000, citingDocuments: 600, citingDocumentBlocks: 3, nearIssues: 2000}
	blockyShape = referencesShape{name: "an issue of many blocks and few links into them", documents: 200, documentBlocks: 40, comments: 1000, commentBlocks: 4,
		asks: 30, messages: 30, citingComments: 300, citingDocuments: 50, citingDocumentBlocks: 2, nearIssues: 300}
	sparseShape = referencesShape{name: "a sparse issue", documents: 5, documentBlocks: 50, comments: 16, commentBlocks: 3,
		asks: 2, messages: 1, citingComments: 45, citingDocuments: 10, citingDocumentBlocks: 2, nearIssues: 50}
)

// referencesShapeSQL writes a shape of issue {key}, in project SHAPE, and its near issues NEAR-1 to
// NEAR-{near}, in project NEAR. Every id is the md5 of a fixed name, so a shape is written alike in
// every database.
//
// The issue's own content: documents d1 to d{docs} with blocks b0 to b{blocks-1}, where every 10th
// document has lost its b0 (no row holds it); comments with blocks b0 to b{cblocks-1}, where every
// 10th comment's b0 is no longer current (its position is null); asks of four parts; and messages
// of two blocks. Each own comment mentions a near issue from its block b1, a mention its own row
// holds too, and block b1 of each own document mentions a citing document, as its own row does.
//
// The links into it: each citing comment of a near issue mentions the issue from its block b0 and
// its own row, and from its block b1 every 3rd links a block of an own comment, every 5th a part of
// an own ask, every 7th a block of an own message and every 11th an own document; every 13th links
// from its b0 the b0 of an own comment that is no longer current. Each block of each citing
// document links a block of an own document, some of them a b0 no row holds, and each citing
// document's own row mentions the issue and an own document. A citing message for every 40 citing
// comments and a citing ask for every 60 mention the issue from a block, as their own rows do.
// Beside them the near issues hold 5,000 comments of three blocks, 5,000 messages of two blocks
// and 2,500 asks of four parts that link nothing, so that no table of blocks is so small that the
// planner reads it whole, where production's hold millions of rows.
//
// Nodes reserved for the person alice, which every other reader is refused: block b1 of every 17th
// own comment, every 19th citing comment, block c0 of every 23rd citing document, every 29th own
// document, every odd citing message and citing ask, and every 5th near issue from NEAR-4, which
// own comments mention. The read leaves a citing message or ask, and an issue it links, to their
// loaders' visibility alone, so these hold the issue, message and ask loaders to it.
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

// seedReferencesShape writes shape for issue key, the number-th issue of project SHAPE, into pool
// in one transaction, and analyzes the tables it wrote, so each plan is planned on the statistics
// the shape gives.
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
	seedInOneTransaction(t, ctx, pool, "seed of "+shape.name, scriptSteps("seed "+shape.name, sql))
	if _, err := pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the seed of %s: %v", shape.name, err)
	}
}

// scriptSteps is script's statements, split at each ";\n", as seedInOneTransaction's steps, each
// named by what and its own text, so a failure prints the statement that failed.
func scriptSteps(what, script string) []struct{ what, statement string } {
	var steps []struct{ what, statement string }
	for statement := range strings.SplitSeq(script, ";\n") {
		if strings.TrimSpace(statement) != "" {
			steps = append(steps, struct{ what, statement string }{what + "\n" + statement, statement})
		}
	}
	return steps
}

// linksIntoOwnContent is how many rows of the five link tables end at the issue key or its own
// content: the issue, one of its documents, asks, comments or messages, or a block of one of them,
// current or not, as a read by a range of node ids reads one.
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
