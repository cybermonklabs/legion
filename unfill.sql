-- For the small database alone, which rehearses one fixture after another: takes out the texts and documents that an earlier fixture added. A measured database is built once and never sees this.
begin;
set local session_replication_role = replica;
delete from public.search_text_versions where event_id >= 9000000000;
delete from public.document_search d using public.artifacts a where a.id = d.artifact_id and a.project_key = 'PADDOC';
delete from public.artifact_versions v using public.artifacts a where a.id = v.artifact_id and a.project_key = 'PADDOC';
delete from public.artifacts where project_key = 'PADDOC';
delete from public.projects where key = 'PADDOC';
drop table if exists corpus.adds, corpus.branches, corpus.papers, corpus.spans, corpus.owed;
update public.issues set tasks_done = null, tasks_total = null, tasks_version = null where tasks_version is not null;
delete from public.issue_task_progress_rules;
commit;
vacuum full analyze public.search_text_versions;
vacuum full analyze public.document_search;
select 'UNFILLED: ' || (select count(*) from public.search_text_versions) || ' texts, ' || (select count(*) from public.document_search) || ' documents';
