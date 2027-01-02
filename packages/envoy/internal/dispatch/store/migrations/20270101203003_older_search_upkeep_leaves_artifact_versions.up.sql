-- 20270101203003_older_search_upkeep_leaves_artifact_versions.up.sql: artifact_versions loses the triggers of the older search upkeep.
--
-- Where search upkeep is active these triggers do nothing. A database whose server removed them already gets no lock from
-- this file: it asks the catalog first. Where they stand, each drop locks artifact_versions alone, and the wait for that lock ends
-- after a second, so reads and writes of the table never queue behind it for longer.
set local lock_timeout = '1s';

do $$
begin
  if exists (select from pg_catalog.pg_trigger where tgrelid = 'public.artifact_versions'::regclass and not tgisinternal
      and tgname in ('artifact_versions_issue_embeddings_enqueue', 'search_coverage_artifact_versions_rows', 'search_coverage_artifact_versions_insert', 'search_coverage_artifact_versions_delete', 'search_coverage_artifact_versions_truncate')) then
    drop trigger if exists artifact_versions_issue_embeddings_enqueue on public.artifact_versions;
    drop trigger if exists search_coverage_artifact_versions_rows on public.artifact_versions;
    drop trigger if exists search_coverage_artifact_versions_insert on public.artifact_versions;
    drop trigger if exists search_coverage_artifact_versions_delete on public.artifact_versions;
    drop trigger if exists search_coverage_artifact_versions_truncate on public.artifact_versions;
  end if;
end
$$;
