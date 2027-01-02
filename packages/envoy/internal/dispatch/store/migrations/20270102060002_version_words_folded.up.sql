-- 20270102060002_version_words_folded.up.sql: each read of a version's search words gets them whole, folded or not.
--
-- A folded version holds a marker in artifact_versions.search: the one word 'folded <version id>'. The text parser makes no
-- word with a space in it, so no text gives that word. Null still says that a version waits for its words, and an empty list
-- that its text has none. An empty list is never folded.
--
-- artifact_version_search is the read of every release. Of a marker it gives the whole list, which
-- artifact_version_folded_words joins from the version's section, and anything else comes back as it is. So a server of a
-- release that folds nothing finds the same versions. The body holds no sub-select and the function is stable, as what it
-- calls is, because PostgreSQL then puts the expression in the place of the call. pg_column_size reads the size of a long
-- list without unpacking it, and a list as short as a marker fails the second test.
--
-- artifact_version_folded_words raises XX001 where the pieces of a folded version or a row of its section are missing, as
-- artifact_version_text does for a missing base. Without that a search would leave the version out and nobody would see why.
-- It reads with the rights of the caller, and the rows that it reads have the keys of the version, because only documents of
-- a project are folded.
--
-- artifact_version_unfold gives the folded versions of a section their own lists back and deletes the section, which the fold
-- does not write again. Where a row or a version's pieces are missing, it makes the lists from the texts. It is for that, for
-- the down file of this one, and for a version whose text was replaced because nobody may read the old one: its section still
-- holds the old words. Where it makes the lists from the texts, the row of an issue version whose spec is one of them keeps its
-- own words and gets only the size of the new list.
--
-- It waits for the lock of the document's room first, which the fold holds until it commits. Without that it would find no
-- folded version and no section while a fold of the same section is under way, answer 0, and the section would stand after it.
-- It locks the cursor row of the keyword table last, so the table's fill goes on while it makes lists.
--
-- artifact_versions_document_search ends when a version older than the searched one changes. Its insert would change nothing
-- then, and would lock the document's row of document_search, which the document's next save needs, until a fold commits.
--
-- The file only makes and replaces functions, so it locks no table. No version is folded when it runs.
create function public.artifact_version_folded_words(p_marker tsvector) returns tsvector
language plpgsql stable parallel safe set search_path = pg_catalog, public, pg_temp as $$
declare
  folded record;
  whole boolean;
  words tsvector;
begin
  select v.artifact_id, v.number, (v.number - 1) / 20 * 20 + 1 as section, f.word_pieces, f.word_starts into folded
    from public.artifact_versions v
    left join public.artifact_version_forms f on f.version_id = v.id
   where v.id = substr((tsvector_to_array(p_marker))[1], 8)::uuid;
  select min(held.word) = '' and bool_and(held.ends is not distinct from held.next_word) into whole
    from (select s.word, s.ends, lead(s.word) over (order by s.word) as next_word
            from public.artifact_version_sections s
           where s.artifact_id = folded.artifact_id and s.section = folded.section) held;
  if whole and folded.word_pieces is not null then
    select string_agg('''' || replace(replace(listed.lexeme, '\', '\\'), '''', '''''') || ''':' || listed.places, ' ')::tsvector into words
      from (select word.lexeme, string_agg(((place.held & 16383) + piece.start)::text
                     || (array['D', 'C', 'B', 'A'])[1 + ((place.held >> 14) & 3)], ',') as places
              from public.artifact_version_sections s
              cross join lateral unnest(s.words) with ordinality word (lexeme, i)
              cross join lateral unnest(s.places[s.starts[word.i] + 1 : coalesce(s.starts[word.i + 1], cardinality(s.places))]) place (held)
              join unnest(folded.word_pieces, folded.word_starts) piece (number, start) on piece.number = place.held >> 16
             where s.artifact_id = folded.artifact_id and s.section = folded.section
               and folded.number - s.section between s.spans[word.i] >> 7 and s.spans[word.i] & 127
             group by word.lexeme) listed;
  end if;
  if words is null then
    raise exception 'the search words of version % of document % are not whole in section %', folded.number, folded.artifact_id, folded.section
      using errcode = 'XX001', hint = format('select artifact_version_unfold(%L, %s)', folded.artifact_id, folded.section);
  end if;
  return words;
end
$$;

create or replace function public.artifact_version_search(p_search tsvector) returns tsvector
language sql stable parallel safe as $$
  select case when pg_catalog.pg_column_size($1) operator(pg_catalog.<) 100
               and $1 operator(pg_catalog.@@) '''folded '':*'::pg_catalog.tsquery
              then public.artifact_version_folded_words($1) else $1 end
$$;

create function public.artifact_version_unfold(p_document uuid, p_section integer) returns integer
language plpgsql volatile set search_path = pg_catalog, public, pg_temp as $$
declare
  unfolded uuid[];
begin
  perform pg_advisory_xact_lock(hashtext(p_document::text));
  perform 1 from public.artifacts d where d.id = p_document for key share;
  select coalesce(array_agg(folded.id), '{}') into unfolded
    from (select v.id from public.artifact_versions v
           where v.artifact_id = p_document and v.number between p_section and p_section + 19
             and pg_column_size(v.search) < 100 and v.search @@ '''folded '':*'::tsquery
             for update) folded;
  begin
    update public.artifact_versions v set search = public.artifact_version_folded_words(v.search) where v.id = any (unfolded);
  exception when data_corrupted then
    update public.artifact_versions v
       set search = public.document_version_words(coalesce(v.markdown, public.artifact_version_text(v.artifact_id, v.number)))
     where v.id = any (unfolded);
  end;
  update public.artifact_version_forms f set word_pieces = null, word_starts = null
    from public.artifact_versions v
   where f.version_id = v.id and v.artifact_id = p_document and v.number between p_section and p_section + 19 and f.word_pieces is not null;
  delete from public.artifact_version_sections s where s.artifact_id = p_document and s.section = p_section;
  perform 1 from public.search_text_versions_fill f where f.id = 1 for update;
  update public.search_text_versions_spec s set spec_vector_bytes = pg_column_size(a.search)
    from public.artifacts d, public.search_text_versions v, public.artifact_versions a
   where d.id = p_document and v.kind = 'issue' and v.id = d.issue_key and v.spec_artifact_id = d.id
     and a.artifact_id = d.id and a.number = v.spec_version and a.id = any (unfolded)
     and s.id = v.id and s.event_seq = v.event_seq and s.spec_vector = 'version';
  return cardinality(unfolded);
end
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
