-- document_words holds one row for each word of a document's newest version, with the places of the word there.
--
-- A search at a past time reads the words of thousands of documents, and document_search keeps the whole list of a
-- document in one value. With a row for each word it reads the rows of its own words alone. No search reads the table
-- yet. The step behind the search words of the versions (Store.StoreDocumentWords) fills it.
--
-- - no is the number of a document, which document_search.words_no names. A document gets it with its first rows and keeps
--   it, so the new row of a word takes the room of its old one in the index, which is sorted by word and then by number.
-- - document_search.words_version names the version that the rows were made from. They count only while that is the
--   document's newest version, so a save by a server of the release before, which knows neither column, leaves no old rows
--   in use.
-- - A row holds at most 64 places, and a word with more has several rows: an entry of the index must stay below 2,704
--   bytes, also for a word of 2,046 bytes. So the index is not unique.
-- - Neither new column has an index. words_version changes with each version, and words_no with the first rows of a
--   document. An index would take each of these writes out of its page, and each would then write the document's whole
--   word list into document_search_vector again.
-- - A search is fast while PostgreSQL answers it from the index alone, so the table is vacuumed after one row in a
--   hundred was written or removed.
--
-- The table is closed to requests. dispatch_document_words reads it for them: for each document of which the rows hold
-- one of the words, it answers those words and their places as a tsvector, where the policies of document_search show the
-- document to the caller.
set local lock_timeout = '500ms';

-- words_no and no are integers: they count documents, and 8 bytes each would make the index a fifth larger.
-- words_version is the type of document_search.number.
alter table public.document_search
  -- squawk-ignore prefer-bigint-over-int
  add column words_no integer,
  -- squawk-ignore prefer-bigint-over-int
  add column words_version integer;

create table public.document_words (
  word text collate "C" not null,
  -- squawk-ignore prefer-bigint-over-int
  no integer not null,
  places text not null
) with (autovacuum_vacuum_scale_factor = 0.01, autovacuum_vacuum_insert_scale_factor = 0.01);
create index document_words_word on public.document_words (word, no) include (places);
create sequence public.document_words_no as integer;
revoke all on sequence public.document_words_no from dispatch_app;

alter table only public.document_words enable row level security;
create policy dispatch_row_security on public.document_words to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.document_words using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on public.document_words from dispatch_app;

create function public.dispatch_document_words(words text[]) returns table (artifact_id uuid, created_at timestamptz, search tsvector)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
rows 1000
as $$
  select t.artifact_id, t.created_at, found.search
    from public.document_search t
    join (select w.no, string_agg('''' || replace(replace(w.word, '\', '\\'), '''', '''''') || ''''
                                  || case when w.places = '' then '' else ':' || w.places end, ' ')::tsvector as search
            from public.document_words w
           where w.word = any(words)
           group by w.no) found on found.no = t.words_no
   where t.words_version = t.number
     and (not (select public.dispatch_request_role()) or t.project_key is not null and ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[]))))))
$$;
revoke all on function public.dispatch_document_words(text[]) from public;
grant execute on function public.dispatch_document_words(text[]) to dispatch_app;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (words_no, words_version) on public.document_search to dispatch_reader;
    grant select (word, no, places) on public.document_words to dispatch_reader;
  end if;
end
$$;
