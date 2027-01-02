-- Drops the sections, and refuses while one stands. Run the down files of 20270102040503 and 20270102040502 first, in this
-- order: without the first, a document that moves fails on a table that is gone.
do $$
begin
  if exists (select from public.artifact_version_sections) then
    raise 'the search words of old versions stand in sections, and nowhere else'
      using hint = 'Stop the fold (DISPATCH_VERSION_FOLD=off). Then run, until it gives no row: select artifact_version_unfold(artifact_id, section) from (select distinct artifact_id, section from artifact_version_sections limit 10) held';
  end if;
end
$$;
set local lock_timeout = '500ms';
lock table public.artifacts in share row exclusive mode nowait;
drop table public.artifact_version_folds, public.artifact_version_sections;
drop function public.artifact_version_sections_row_security_stamp();
delete from public.key_fills where table_name = 'artifact_version_sections';
delete from schema_migrations where version = 20270102040501;
