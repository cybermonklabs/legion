begin;

do $$
begin
	if (select count(*) from loadtest_restore.source where record->>'kind' = 'seed' and record->>'seed_manifest' <> '') <> 1 then
		raise exception 'seed-derived-rows: the database does not record that it was restored from one seed (loadtest_restore.source)';
	end if;
end $$;

with added as (
	insert into public.document_search (artifact_id, number, created_at, search)
	select distinct on (v.artifact_id) v.artifact_id, v.number, v.created_at, v.search from public.artifact_versions v
	where v.markdown is not null and not exists (select from public.document_search d where d.artifact_id = v.artifact_id)
	order by v.artifact_id, v.number desc returning 1)
select count(*) as rows_added_to_document_search from added;

with added as (
	insert into public.issue_sessions as held (issue_key, session_id, first_at)
	select issue_key, actor->>'id', min(created_at) from public.events
	where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null group by 1, 2
	on conflict (issue_key, session_id) do update set first_at = excluded.first_at where excluded.first_at < held.first_at returning 1)
select count(*) as rows_written_to_issue_sessions from added;

with added as (
	insert into public.session_titles as held (session_id, title, titled_at)
	select distinct on (actor->>'id') actor->>'id', actor->'origin'->>'session_title', created_at from public.events
	where actor->>'kind' = 'session' and actor->>'id' is not null and actor->'origin'->>'session_title' <> ''
	order by actor->>'id', created_at desc, id
	on conflict (session_id) do update set title = excluded.title, titled_at = excluded.titled_at where excluded.titled_at > held.titled_at returning 1)
select count(*) as rows_written_to_session_titles from added;

with named as (
	update public.embeddings e set project_key = o.project_key
	from (select kind, id, public.embeddings_owner_project_key(kind, id) as project_key from public.embeddings where project_key is null) o
	where (e.kind, e.id) = (o.kind, o.id) and o.project_key is not null returning 1)
select count(*) as rows_named_in_embeddings from named;

with named as (
	update public.embedding_queue q set project_key = o.project_key
	from (select kind, id, public.embeddings_owner_project_key(kind, id) as project_key from public.embedding_queue where project_key is null) o
	where (q.kind, q.id) = (o.kind, o.id) and o.project_key is not null returning 1)
select count(*) as rows_named_in_embedding_queue from named;

create temporary table older_comments on commit drop as
select c.id::text as id, c.author, c.created_at as at, i.project_key, coalesce(e.id, 0) as source_event, anchor.ref_key as anchored_to,
	case when c.author->>'kind' = 'user' then 'person' else 'session' end as author_kind,
	case when c.author->>'kind' = 'user' then lower(c.author->>'id') else c.author->>'id' end as author_id
from public.comments c join public.issues i on i.key = c.issue_key
left join public.artifacts anchor on anchor.id = (c.anchor->>'artifact_id')::uuid
left join (select payload->>'id' as comment, min(id) as id from public.events where type = 'comment.created' group by 1) e on e.comment = c.id::text
where c.node_kind is null and c.author->>'kind' in ('session', 'user');

with added as (
	insert into public.graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
	select 'comment', id, 'comment', 'project', 'live', at, author, source_event, project_key from older_comments
	on conflict (kind, id) do nothing returning 1)
select count(*) as comments_added_to_graph_nodes from added;

with added as (
	insert into public.graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
	select distinct on (author_kind, author_id) author_kind, author_id, author_kind, 'project', 'live', at, author, source_event
	from older_comments order by author_kind, author_id, at, source_event, id
	on conflict (kind, id) do nothing returning *), stated as (
	insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
	select kind, id, v.attribute, 'value', v.held, made_at, made_by, source_event from added
	cross join (values ('visibility', 'project'), ('state', 'live')) v (attribute, held)
	on conflict do nothing)
select count(*) as authors_added_to_graph_nodes from added;

with added as (
	insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
	select 'comment', c.id, v.relation, v.to_kind, v.to_id, c.at, c.author, c.source_event from older_comments c
	cross join lateral (values ('visibility', 'value', 'project'), ('state', 'value', 'live'), ('project', 'value', c.project_key),
		('anchored_to', 'artifact', c.anchored_to), ('authored_by', c.author_kind, c.author_id)) v (relation, to_kind, to_id)
	where v.to_id is not null order by c.id
	on conflict do nothing returning 1)
select count(*) as rows_added_to_graph_tuples from added;

alter table public.comments disable trigger comments_watermark, disable trigger zz_row_security_stamp_unfilled;
with named as (
	update public.comments c set node_kind = 'comment', node_address = c.id::text from older_comments o where c.id = o.id::uuid returning 1)
select count(*) as rows_named_in_comments from named;
set constraints all immediate;
alter table public.comments enable always trigger comments_watermark, enable trigger zz_row_security_stamp_unfilled;

with listed as (
	select c.id, c.issue_key, c.artifact_id, c.created_at, exists (select from public.comment_list_marks m where m.comment_id = c.id) as held
	from public.comments c), owed as (
	select id, issue_key, artifact_id from listed where not held order by created_at desc, id desc
	limit (select greatest(0, ceil(0.2856 * count(*)) - count(*) filter (where held)) from listed))
select count(public.comment_list_mark(issue_key, artifact_id, id)) as rows_added_to_comment_list_marks from owed;

select count(public.comment_watermark_bump(o.issue_key, null)) as rows_added_to_comment_watermarks
from (select distinct issue_key from public.comments where issue_key is not null) o
where not exists (select from public.comment_watermarks w where w.issue_key = o.issue_key);

with versions as (
	select v.artifact_id, v.number, v.created_at, exists (select from public.question_version_revisions r where (r.artifact_id, r.number) = (v.artifact_id, v.number)) as held
	from public.artifact_versions v where v.markdown is not null), owed as (
	select artifact_id, number from versions where not held order by created_at desc, artifact_id, number desc
	limit (select greatest(0, ceil(0.4446 * count(*)) - count(*) filter (where held)) from versions))
select count(public.question_version_bump(artifact_id, number)) as rows_added_to_question_version_revisions from owed;

with owners as (
	select i.key, i.created_at, exists (select from public.question_owner_revisions r where r.issue_key = i.key) as held
	from public.issues i where exists (select from public.artifacts a where a.issue_key = i.key)), owed as (
	select key from owners where not held order by created_at desc, key desc
	limit (select greatest(0, ceil(0.2512 * count(*)) - count(*) filter (where held)) from owners))
select count(public.question_owner_bump(key, null)) as rows_added_to_question_owner_revisions from owed;

select format('issue_facts holds %s rows and issue_filings %s, and this file adds none: the server writes them only for a project that Legion works in, and the seed holds %s such projects',
	(select count(*) from public.issue_facts), (select count(*) from public.issue_filings), count(*)) as left_as_they_are
from public.projects p where exists (select from public.legion_settings l where l.project = p.key) or exists (select from public.legion_observations o where o.project = p.key);

update loadtest_restore.source set record = record || jsonb_build_object('seed_name', regexp_replace(record->>'seed_manifest', '\.json$', '') || '+rows1');
select record->>'seed_name' as seed from loadtest_restore.source;

commit;
