-- Drops the sections, and refuses while one stands. Run the down files of 20270102060003 and 20270102060002 first, in this
-- order: without the first, a document that moves fails on a table that is gone.
do $$
begin
  if exists (select from public.artifact_version_sections) then
    raise 'the search words of old versions stand in sections, and nowhere else'
      using hint = 'Stop the fold (DISPATCH_VERSION_FOLD=off). Then run, until it gives no row: select artifact_version_unfold(artifact_id, section) from ((select distinct artifact_id, section from artifact_version_sections limit 10) union (select distinct artifact_id, section from (select v.artifact_id, (v.number - 1) / 20 * 20 + 1 as section from artifact_version_forms f join artifact_versions v on v.id = f.version_id where f.word_pieces is not null limit 200) lost)) held';
  end if;
end
$$;
set local lock_timeout = '500ms';
lock table public.artifacts in share row exclusive mode nowait;
drop table public.artifact_version_folds, public.artifact_version_sections;
drop function public.artifact_version_sections_row_security_stamp();
delete from public.key_fills where table_name = 'artifact_version_sections';
delete from schema_migrations where version = 20270102060001;
