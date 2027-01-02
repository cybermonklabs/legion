package refs

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type referencesShape struct {
	name                                                               string
	documents, documentBlocks, comments, commentBlocks, asks, messages int
	citingComments, citingDocuments, citingDocumentBlocks, nearIssues  int
}

var sparseShape = referencesShape{name: "a sparse issue", documents: 5, documentBlocks: 50, comments: 16, commentBlocks: 3,
	asks: 2, messages: 1, citingComments: 45, citingDocuments: 10, citingDocumentBlocks: 2, nearIssues: 50}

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
insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
  select 'comment', md5('{key}-own-comment-' || n)::uuid, 'b1', 'mentions', 'issue', 'NEAR-' || (n % {near} + 1), now()
  from generate_series(1, {comments}) n;
insert into asks (id, issue_key, author, question)
  select md5('{key}-own-ask-' || n)::uuid, '{key}', '{"kind":"user","id":"alice"}', 'Own ask ' || n from generate_series(1, {asks}) n;
insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
  select md5('{key}-own-ask-' || n)::uuid, 'p' || b, 'ask/' || md5('{key}-own-ask-' || n)::uuid || '#p' || b, b, 'question', 'sha', 'Own ask part', 1, now()
  from generate_series(1, {asks}) n cross join generate_series(0, 3) b;
insert into comments (id, issue_key, author, body)
  select md5('{key}-own-message-' || n)::uuid, '{key}', '{"kind":"user","id":"alice"}', 'Own message ' || n from generate_series(1, {messages}) n;
insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
  select md5('{key}-own-message-' || n)::uuid, 'b' || b, 'comment/' || md5('{key}-own-message-' || n)::uuid || '#b' || b, b, 'paragraph', 'sha', 'Own message block', now(), 1, now()
  from generate_series(1, {messages}) n cross join generate_series(0, 1) b;
insert into comments (id, issue_key, author, body)
  select md5('{key}-citing-comment-' || n)::uuid, 'NEAR-' || (n % {near} + 1), '{"kind":"user","id":"bob"}', 'Citing comment ' || n || ' of {key}'
  from generate_series(1, {citers}) n;
insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
  select md5('{key}-citing-comment-' || n)::uuid, 'b' || b, 'comment/' || md5('{key}-citing-comment-' || n)::uuid || '#b' || b, b, 'paragraph', 'sha', 'Citing block', 1, now()
  from generate_series(1, {citers}) n cross join generate_series(0, 1) b;
insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
  select 'comment', md5('{key}-citing-comment-' || n)::uuid, 'b0', 'mentions', 'issue', '{key}', now()
  from generate_series(1, {citers}) n
  union all
  select 'comment', md5('{key}-citing-comment-' || n)::uuid, 'b1', 'mentions', 'block',
         'comment/' || md5('{key}-own-comment-' || (n % {comments} + 1))::uuid || '#b' || (n % {cblocks}), now()
  from generate_series(1, {citers}) n where n % 3 = 0
  union all
  select 'comment', md5('{key}-citing-comment-' || n)::uuid, 'b1', 'mentions', 'block',
         'ask/' || md5('{key}-own-ask-' || (n % greatest({asks}, 1) + 1))::uuid || '#p' || (n % 4), now()
  from generate_series(1, {citers}) n where n % 5 = 0 and {asks} > 0
  union all
  select 'comment', md5('{key}-citing-comment-' || n)::uuid, 'b1', 'mentions', 'block',
         'comment/' || md5('{key}-own-message-' || (n % greatest({messages}, 1) + 1))::uuid || '#b' || (n % 2), now()
  from generate_series(1, {citers}) n where n % 7 = 0 and {messages} > 0
  union all
  select 'comment', md5('{key}-citing-comment-' || n)::uuid, 'b1', 'mentions', 'artifact',
         '{key}/d' || (n % {docs} + 1), now()
  from generate_series(1, {citers}) n where n % 11 = 0
  union all
  select 'comment', md5('{key}-citing-comment-' || n)::uuid, 'b0', 'mentions', 'block',
         'comment/' || md5('{key}-own-comment-' || (10 * (n % greatest({comments} / 10, 1) + 1)))::uuid || '#b0', now()
  from generate_series(1, {citers}) n where n % 13 = 0 and {comments} >= 10;
insert into asks (id, issue_key, author, question)
  select md5('{key}-citing-ask-' || n)::uuid, 'NEAR-' || (n % {near} + 1), '{"kind":"user","id":"bob"}', 'Citing ask ' || n || ' of {key}'
  from generate_series(1, {citers} / 60) n;
insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
  select md5('{key}-citing-ask-' || n)::uuid, 'p0', 'ask/' || md5('{key}-citing-ask-' || n)::uuid || '#p0', 0, 'question', 'sha', 'Citing ask part', 1, now()
  from generate_series(1, {citers} / 60) n;
insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
  select 'ask', md5('{key}-citing-ask-' || n)::uuid, 'p0', 'mentions', 'issue', '{key}', now()
  from generate_series(1, {citers} / 60) n;
insert into comments (id, issue_key, author, body)
  select md5('{key}-background-comment-' || n)::uuid, 'NEAR-' || (n % {near} + 1), '{"kind":"user","id":"bob"}', 'Background comment ' || n
  from generate_series(1, 5000) n;
insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
  select md5('{key}-background-comment-' || n)::uuid, 'b' || b, 'comment/' || md5('{key}-background-comment-' || n)::uuid || '#b' || b, b, 'paragraph', 'sha', 'Background block', 1, now()
  from generate_series(1, 5000) n cross join generate_series(0, 2) b;
insert into comments (id, issue_key, author, body)
  select md5('{key}-background-message-' || n)::uuid, 'NEAR-' || (n % {near} + 1), '{"kind":"user","id":"bob"}', 'Background message ' || n
  from generate_series(1, 5000) n;
insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
  select md5('{key}-background-message-' || n)::uuid, 'b' || b, 'comment/' || md5('{key}-background-message-' || n)::uuid || '#b' || b, b, 'paragraph', 'sha', 'Background block', now(), 1, now()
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
insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, created_version)
  select 'artifact', md5('{key}-citing-doc-' || n)::uuid, 'c' || b, 'mentions', 'block',
         '{key}/d' || ((n * {citeblocks} + b) % {docs} + 1) || '#b' || ((n + b) % {blocks}), now(), 1
  from generate_series(1, {citedocs}) n cross join generate_series(0, {citeblocks} - 1) b;
insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
  select 'artifact', md5('{key}-citing-doc-' || n)::uuid, '', 'mentions', 'issue', '{key}', now() from generate_series(1, {citedocs}) n
  union all
  select 'artifact', md5('{key}-citing-doc-' || n)::uuid, '', 'mentions', 'artifact', '{key}/d' || (n % {docs} + 1), now() from generate_series(1, {citedocs}) n;
insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, created_version)
  select 'artifact', md5('{key}-own-doc-' || n)::uuid, 'b1', 'mentions', 'artifact', 'NEAR-' || ((n % greatest({citedocs}, 1) + 1) % {near} + 1) || '/{key}-cite' || (n % greatest({citedocs}, 1) + 1), now(), 1
  from generate_series(1, {docs}) n where {citedocs} > 0;
set constraints all immediate;
`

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
	steps := scriptSteps("seed "+shape.name, sql)
	off, on := afterRowTriggerSteps(t, ctx, pool, append(insertedTables(sql), "graph_tuples"))
	seedInOneTransaction(t, ctx, pool, "seed of "+shape.name, slices.Concat(off, steps, on))
	if _, err := pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the seed of %s: %v", shape.name, err)
	}
}

func scriptSteps(what, script string) []struct{ what, statement string } {
	var steps []struct{ what, statement string }
	for statement := range strings.SplitSeq(script, ";\n") {
		if strings.TrimSpace(statement) != "" {
			steps = append(steps, struct{ what, statement string }{what + "\n" + statement, statement})
		}
	}
	return steps
}

var insertInto = regexp.MustCompile(`(?m)^insert into (\w+)`)

func insertedTables(script string) []string {
	var tables []string
	for _, match := range insertInto.FindAllStringSubmatch(script, -1) {
		if !slices.Contains(tables, match[1]) {
			tables = append(tables, match[1])
		}
	}
	return tables
}

func afterRowTriggerSteps(t *testing.T, ctx context.Context, pool *store.Pool, tables []string) (off, on []struct{ what, statement string }) {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select format('alter table %s disable trigger %I', g.tgrelid::regclass, g.tgname),
		       format('alter table %s %s %I', g.tgrelid::regclass,
		              case g.tgenabled when 'A' then 'enable always trigger' when 'R' then 'enable replica trigger' else 'enable trigger' end, g.tgname)
		from pg_trigger g
		where g.tgrelid = any($1::text[]::regclass[]) and not g.tgisinternal and g.tgenabled <> 'D'
		  and g.tgtype & 1 = 1 and g.tgtype & 66 = 0
		order by g.tgrelid::regclass::text, g.tgname
	`, tables)
	if err != nil {
		t.Fatalf("list the row triggers after the rows of %v: %v", tables, err)
	}
	steps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var step [2]string
		err := row.Scan(&step[0], &step[1])
		return step, err
	})
	if err != nil {
		t.Fatalf("list the row triggers after the rows of %v: %v", tables, err)
	}
	for _, step := range steps {
		off = append(off, struct{ what, statement string }{step[0], step[0]})
		on = append(on, struct{ what, statement string }{step[1], step[1]})
	}
	return off, on
}
