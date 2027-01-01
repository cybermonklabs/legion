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

update loadtest_restore.source set record = record || jsonb_build_object('seed_name', regexp_replace(record->>'seed_manifest', '\.json$', '') || '+rows1');
select record->>'seed_name' as seed from loadtest_restore.source;

commit;
