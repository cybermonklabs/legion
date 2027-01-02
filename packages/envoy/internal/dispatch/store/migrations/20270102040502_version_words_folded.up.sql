-- 20270102040502_version_words_folded.up.sql: each read of a version's search words gets them whole, folded or not.
--
-- A folded version holds a marker in artifact_versions.search: the one word 'folded <version id>'. The text parser makes no
-- word with a space in it, so no text gives that word. Null still says that a version waits for its words, and an empty list
-- that its text has none.
--
-- artifact_version_search is the read of every release. Of a marker it gives the whole list, which
-- artifact_version_folded_words joins from the version's section, and anything else comes back as it is. So a server of a
-- release that folds nothing finds the same versions. The body holds no sub-select and the function is stable, as what it
-- calls is, because PostgreSQL then puts the expression in the place of the call. pg_column_size reads the size of a long
-- list without unpacking it, and a list as short as a marker fails the second test.
--
-- artifact_versions_document_search ends when a version older than the searched one changes. Its insert would change nothing
-- then, and would lock the document's row of document_search, which the document's next save needs, until a fold commits.
--
-- The file only makes and replaces functions, so it locks no table. No version is folded when it runs.
create function public.artifact_version_folded_words(p_marker tsvector) returns tsvector
language sql stable parallel safe as $$
  with version as materialized (
    select v.artifact_id, v.number, (v.number - 1) / 20 * 20 + 1 as section, f.word_pieces, f.word_starts
      from public.artifact_versions v
      join public.artifact_version_forms f on f.version_id = v.id
     where v.id = substr((tsvector_to_array(p_marker))[1], 8)::uuid
  ), pieces as materialized (
    select piece.number, piece.start
      from version cross join lateral unnest(version.word_pieces, version.word_starts) piece (number, start)
  ), listed as (
    select word.lexeme, string_agg(((place.held & 16383) + piece.start)::text
             || (array['D', 'C', 'B', 'A'])[1 + ((place.held >> 14) & 3)], ',') as places
      from version
      join public.artifact_version_sections s on s.artifact_id = version.artifact_id and s.section = version.section
      cross join lateral unnest(s.words) with ordinality word (lexeme, i)
      cross join lateral unnest(s.places[s.starts[word.i] + 1 : coalesce(s.starts[word.i + 1], cardinality(s.places))]) place (held)
      join pieces piece on piece.number = place.held >> 16
     where version.number - version.section between s.spans[word.i] >> 7 and s.spans[word.i] & 127
     group by word.lexeme
  )
  select coalesce(string_agg('''' || replace(replace(lexeme, '\', '\\'), '''', '''''') || ''':' || places, ' '), '')::tsvector
    from listed
$$;

create or replace function public.artifact_version_search(p_search tsvector) returns tsvector
language sql stable parallel safe as $$
  select case when pg_column_size($1) < 100 and $1 @@ '''folded '':*'::tsquery
              then public.artifact_version_folded_words($1) else $1 end
$$;

create or replace function public.artifact_versions_document_search() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'UPDATE' and old.search is null and new.search is not null
     and new.markdown is not distinct from old.markdown then
    return null;
  end if;
  if tg_op = 'UPDATE' and exists (select from document_search d where d.artifact_id = new.artifact_id and d.number > new.number) then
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
