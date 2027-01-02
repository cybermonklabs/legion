-- Puts the functions of the release before back. A folded version's words stand only in its section, which those do not read,
-- so this refuses while one is folded. artifact_version_unfold gives the lists back, a section at a time.
--
-- The test reads the whole of artifact_versions, once, when a person runs this file. The sections and the pieces alone would
-- not show a version that lost both, and the release before would leave that version out of each search without a word.
do $$
begin
  if exists (select from public.artifact_versions v where pg_column_size(v.search) < 100 and v.search @@ '''folded '':*'::tsquery) then
    raise 'a version keeps its search words in a section, which the release before does not read'
      using hint = 'Stop the fold (DISPATCH_VERSION_FOLD=off). Then run, until it gives no row: select artifact_version_unfold(artifact_id, section) from ((select distinct artifact_id, section from artifact_version_sections limit 10) union (select distinct artifact_id, section from (select v.artifact_id, (v.number - 1) / 20 * 20 + 1 as section from artifact_version_forms f join artifact_versions v on v.id = f.version_id where f.word_pieces is not null limit 200) lost)) held. If this refuses after that, run once: select artifact_version_unfold(artifact_id, section) from (select distinct v.artifact_id, (v.number - 1) / 20 * 20 + 1 as section from artifact_versions v where pg_column_size(v.search) < 100 and v.search @@ ''''''folded '''':*''::tsquery) held';
  end if;
end
$$;
create or replace function public.artifact_version_search(p_search tsvector) returns tsvector
language sql immutable parallel safe as $$
  select $1
$$;
drop function public.artifact_version_unfold(uuid, integer);
drop function public.artifact_version_folded_words(tsvector);
create or replace function public.artifact_versions_document_search() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'UPDATE' and old.search is null and new.search is not null
     and new.markdown is not distinct from old.markdown then
    return null;
  end if;
  insert into document_search (artifact_id, number, created_at, search)
  values (new.artifact_id, new.number, new.created_at, new.search)
  on conflict (artifact_id) do update
     set number = excluded.number, created_at = excluded.created_at, search = excluded.search
   where excluded.number >= document_search.number;
  return null;
end;
$$;
delete from schema_migrations where version = 20270102060002;
