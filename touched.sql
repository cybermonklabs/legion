\set ON_ERROR_STOP 1
-- The rows of the generator that the tester's scripts changed, without those that they added.
with mark as (select age(xmin) as x from pg_class where oid = 'corpus.thread_was'::regclass)
select 'comments', id::text from public.comments, mark where age(comments.xmin) <= x and body <> 'A mention of an agent.' and coalesce(author->>'id', '') not like 'fixture-%'
union all select 'artifacts', id::text from public.artifacts, mark where age(artifacts.xmin) <= x
union all select 'artifact_versions', artifact_id || '/' || number from public.artifact_versions, mark where age(artifact_versions.xmin) <= x order by 1, 2;
