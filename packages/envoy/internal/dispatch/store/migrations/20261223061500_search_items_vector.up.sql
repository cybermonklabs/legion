-- 20261223061500_search_items_vector.up.sql - the vector a reader of search_items tests a row by key,
-- and the words read of a search's condition over every row's form.
--
-- From this release the search items worker and fill write a document's row, and an item's row whose
-- vector holds more than search_items_row_lexeme_bound() lexemes, with an empty search: their lexemes
-- are matched from the search chunks (20261221070000), so no GIN of search_items holds them. The text
-- stays, so the bm25 indexes stay current. A row's vector is then the row's own where it is not
-- empty; else a document's is the version its reader reads (document_search_current); else an
-- item's is the vector of its latest owed row that holds one, by seq, which a write left (the
-- worker's own, or search_items_chunk_owed's for a write of another build), else its complete
-- state's, else the empty vector of an item that holds no word. That is the vector the release
-- before writes into the row.
--
-- search_items_vector inlines into the statement that calls it, since it is one expression of SQL
-- with no subquery, so a row whose vector is not empty costs no call; search_items_chunked_vector
-- is called for an empty row alone. It reads a document's state and its document_search row each by
-- its key, the reading rule of document_search_current written out: through the view's arms the
-- planner may read every document's state.
--
-- search_items_words(arms, condition, most, budget) answers the kind and ctid of the first `most`
-- rows the statement `arms` answers for the tsquery `condition`, bound as $1 and `most` as $2, as
-- search_condition_words (20261218151056) answers them from search_items_search alone, which the
-- release before calls and this one leaves as it is. arms is the reader's own text of each arm of a
-- row's form (api.searchItemsWordsArms): it reads the chunks through the same reader the count
-- reads them by. The function holds that one's settings and budget: sequential scans off and bitmap
-- scans on, so each GIN read is a bitmap scan, work_mem at 16 MB, so the bitmap stays exact, and a
-- stop once `budget` has passed, checked every 256 rows, with one more row of no kind and no ctid
-- that marks the answer incomplete. PostgreSQL never inlines a function that sets a setting, nor one
-- in PL/pgSQL, so arms is planned under these settings alone, at each call, with condition and most
-- as its parameters. search_path puts pg_catalog first, so no object of public stands in for one of
-- the system's, and then public, whose tables and functions arms names unqualified.
--
-- Locks: create function writes pg_proc; validating the SQL functions' bodies takes ACCESS SHARE on
-- the tables they read, and no row is read or written.
create function search_items_chunked_vector(p_kind text, p_id text) returns tsvector
language sql stable parallel safe as $$
  select case when p_kind = 'document' then
           coalesce((select v.search from search_chunk_state st
                       join artifact_versions v on v.artifact_id = st.artifact_id and v.number = st.number
                      where st.kind = 'document' and st.id = p_id
                        and not exists (select from document_search d where d.artifact_id = st.artifact_id and d.number > st.number)),
                    (select d.search from document_search d where d.artifact_id = p_id::uuid),
                    ''::tsvector)
         else
           coalesce((select o.vector from search_chunk_owed o
                      where o.kind = p_kind and o.id = p_id and o.vector is not null
                      order by o.seq desc limit 1),
                    (select st.vector from search_chunk_state st where st.kind = p_kind and st.id = p_id),
                    ''::tsvector)
         end
$$;

create function search_items_vector(p_kind text, p_id text, p_search tsvector) returns tsvector
language sql stable parallel safe as $$
  select case when length(p_search) > 0 then p_search else search_items_chunked_vector(p_kind, p_id) end
$$;

create function search_items_words(arms text, condition tsquery, most integer, budget interval)
returns table (kind text, item tid)
language plpgsql stable
set enable_seqscan = off
set enable_bitmapscan = on
set work_mem = '16MB'
set search_path = pg_catalog, public
as $$
declare
  stop timestamptz := clock_timestamp() + budget;
  seen integer := 0;
begin
  for kind, item in execute arms using condition, most loop
    return next;
    seen := seen + 1;
    if seen % 256 = 0 and clock_timestamp() > stop then
      kind := null;
      item := null;
      return next;
      return;
    end if;
  end loop;
end $$;
