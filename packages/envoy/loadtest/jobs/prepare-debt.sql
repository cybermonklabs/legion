-- Read only raw gate populations. The limit applies after membership, never to the gate itself.
-- Schema probes avoid referencing optional columns or tables absent on older builds, and avoid
-- serializing body-bearing rows.
begin transaction read only;
set local statement_timeout = '15s';
set local lock_timeout = '1s';

select to_regclass('public.artifact_retirements') is not null as has_retirements,
  exists (select 1 from pg_attribute
    where attrelid = to_regclass('public.doc_settlements_pending')
      and attname = 'tried_at' and not attisdropped) as has_settlement_tried,
  exists (select 1 from pg_attribute
    where attrelid = to_regclass('public.comments')
      and attname = 'deleted_at' and not attisdropped) as has_comment_deleted,
  exists (select 1 from pg_attribute
    where attrelid = to_regclass('public.messages')
      and attname = 'deleted_at' and not attisdropped) as has_message_deleted \gset

\if :has_retirements
\set retired 'exists (select 1 from public.artifact_retirements r where r.artifact_id = b.artifact_id)'
\else
\set retired 'null::boolean'
\endif

\if :has_settlement_tried
\set settlement_tried 's.tried_at'
\else
\set settlement_tried 'null::timestamptz'
\endif

\if :has_comment_deleted
\set comment_deleted 'c.deleted_at is not null'
\else
\set comment_deleted 'null::boolean'
\endif

\if :has_message_deleted
\set message_deleted 'm.deleted_at is not null'
\else
\set message_deleted 'null::boolean'
\endif

with document_ids as materialized (
  select artifact_id, version from public.document_block_versions
  where version is null order by artifact_id limit 201
), grammar_ids as materialized (
  select kind, id, enqueued_at from public.block_grammar_owed order by enqueued_at, kind, id limit 201
), documents as (
  select b.artifact_id, b.version, a.id is not null as artifact_exists,
    a.kind as artifact_kind, :retired as retired,
    a.issue_key is not null as has_issue_owner,
    case when a.issue_key is not null then exists (select 1 from public.issues i where i.key = a.issue_key)
      end as issue_owner_exists,
    a.project_key is not null as has_project_owner,
    case when a.project_key is not null then exists (select 1 from public.projects p where p.key = a.project_key)
      end as project_owner_exists,
    a.session_id is not null as has_session_owner,
    v.number as latest_version, v.markdown is not null as latest_has_markdown,
    octet_length(v.markdown) as latest_markdown_bytes, octet_length(v.content) as latest_content_bytes,
    m.number as latest_markdown_version, m.created_at as latest_version_at,
    s.artifact_id is not null as settlement_pending, s.marked_at as settlement_pending_at,
    :settlement_tried as settlement_tried_at
  from document_ids b
  left join public.artifacts a on a.id = b.artifact_id
  left join lateral (select number, markdown, content from public.artifact_versions
    where artifact_id = b.artifact_id order by number desc limit 1) v on true
  left join lateral (select number, created_at from public.artifact_versions
    where artifact_id = b.artifact_id and markdown is not null order by number desc limit 1) m on true
  left join public.doc_settlements_pending s on s.artifact_id = b.artifact_id
), grammar as (
  select q.kind, q.id, q.enqueued_at,
    coalesce(c.id, a.id, m.id) is not null as source_found,
    case q.kind when 'comment' then c.id is not null when 'ask' then a.id is not null
      when 'message' then m.id is not null and m.issue_key is not null end as issue_scoped_source_found,
    case q.kind when 'comment' then c.issue_key is not null when 'ask' then a.issue_key is not null
      when 'message' then m.issue_key is not null end as has_issue_owner,
    case when coalesce(c.issue_key, a.issue_key, m.issue_key) is not null then
      exists (select 1 from public.issues i where i.key = coalesce(c.issue_key, a.issue_key, m.issue_key))
      end as issue_owner_exists,
    coalesce(c.artifact_id, a.artifact_id) is not null as has_document_owner,
    case when coalesce(c.artifact_id, a.artifact_id) is not null then
      exists (select 1 from public.artifacts d where d.id = coalesce(c.artifact_id, a.artifact_id))
      end as document_owner_exists,
    case q.kind when 'comment' then :comment_deleted
      when 'message' then :message_deleted else false end as source_deleted,
    case q.kind when 'comment' then length(c.body) when 'ask' then length(a.question)
      when 'message' then length(m.body) end as source_characters,
    case q.kind when 'comment' then octet_length(c.body) when 'ask' then octet_length(a.question)
      when 'message' then octet_length(m.body) end as source_bytes
  from grammar_ids q
  left join public.comments c on q.kind = 'comment' and c.id = q.id
  left join public.asks a on q.kind = 'ask' and a.id = q.id
  left join public.messages m on q.kind = 'message' and m.id = q.id
)
select json_build_object(
  'documents', json_build_object('truncated', (select count(*) > 200 from document_ids),
    'rows', coalesce((select json_agg(d) from
      (select * from documents order by artifact_id limit 200) d), '[]'::json)),
  'grammar', json_build_object('truncated', (select count(*) > 200 from grammar_ids),
    'rows', coalesce((select json_agg(g) from
      (select * from grammar order by enqueued_at, kind, id limit 200) g), '[]'::json)));

commit;
