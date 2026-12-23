-- 20261223041226_search_items_chunk_owed.up.sql - every build's write of an item's search_items row
-- owes the item its search chunks (20261221070000) where the item is matched from them.
--
-- An item (an issue, a comment, an ask or a message) whose vector holds more lexemes than
-- search_items_row_lexeme_bound() is matched from its chunks, so no GIN of search_items need hold its
-- vector. search_items_chunk_owed owes such an item its build at each write of its row, by this
-- release or by the release before, which writes rows whole: an insert or update of a row over the
-- bound, and an insert, update or delete of a row whose owner has a chunk state or an owed row, so a
-- state is never left behind its row unowed. The owed row holds the row's new vector, or no vector
-- for a delete. It is an insert alone, so a write waits for no pass that holds the owner's rows.
-- Every writer of search_items holds the search items key to its commit (store's
-- lockSearchItemsQuery), so the owed rows' seq order is the order of the writes.
--
-- Locks: create trigger takes SHARE ROW EXCLUSIVE on search_items, which waits for the table's open
-- writers (the worker's and the fill's batches, the release before's included) and holds new ones
-- while this transaction runs; lock_timeout bounds that wait to 500 ms, as 20261221032447 does, and
-- the runner tries again. No row is read or written. Rolling back is the down file, whatever the
-- state: the item chunks are read by no build before this one.
set local lock_timeout = '500ms';

-- store.SearchItemsRowLexemeBound: the most lexemes an item's row holds in its vector, so that one
-- item's entries in every GIN of search_items fit one worker batch's budget.
create function search_items_row_lexeme_bound() returns integer
language sql immutable parallel safe as $$
  select 750
$$;

create function search_items_chunk_owed() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    if old.kind <> 'document'
        and (exists (select from search_chunk_state s where s.kind = old.kind and s.id = old.id)
          or exists (select from search_chunk_owed o where o.kind = old.kind and o.id = old.id)) then
      insert into search_chunk_owed (kind, id, owed_at, next_attempt_at)
      values (old.kind, old.id, clock_timestamp(), clock_timestamp());
    end if;
    return null;
  end if;
  if new.kind <> 'document'
      and (length(new.search) > search_items_row_lexeme_bound()
        or exists (select from search_chunk_state s where s.kind = new.kind and s.id = new.id)
        or exists (select from search_chunk_owed o where o.kind = new.kind and o.id = new.id)) then
    insert into search_chunk_owed (kind, id, vector, owed_at, next_attempt_at)
    values (new.kind, new.id, new.search, clock_timestamp(), clock_timestamp());
  end if;
  return null;
end;
$$;

create trigger search_items_chunk_owed after insert or update or delete on search_items
  for each row execute function search_items_chunk_owed();
