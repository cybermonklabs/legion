-- 20261218181249_file_text_search_items_queue.up.sql
--
-- Owes the search table (20261201082431's search_items) the item of each file whose file text
-- changes (20261218080734's file_text), as 20261201082432 owes it each document whose
-- document_search row changes (INFRA-9261 R1, R3).
--
-- file_text_search_items_queue runs after each insert or delete of a file_text row, and after each
-- update that changes its state or its text, and queues the file as a document item
-- (search_items_queue, kind 'document'). The worker (store.DrainSearchItemsQueue) then reads the
-- file through the document source (store.searchItemSources): a row in state text writes the item,
-- and any other state, or no row, deletes it. An update of the claim alone (claimed_at, failures)
-- queues nothing: the extractor claims each owed row every time it reads it.
--
-- The files stored before 20261218080735 reach the table through this trigger too: each gets its
-- text from the extractor, whose write is an update of state, so the search items fill does not
-- run again.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on file_text, which waits for the file text
-- writes in flight and holds every later one until this transaction commits; this migration reads
-- and writes nothing else. lock_timeout is half a second, below deadlock_timeout, as
-- 20261201082432_search_items_queue's header gives the reason for.
--
-- The way back is an image rollback alone: the release before reads no file item, and the worker
-- of the release before deletes a file's item as it reads the artifact through a source that does
-- not name it. To drop it by hand:
--   drop trigger file_text_search_items_queue on file_text;
--   drop function file_text_search_items_queue();
--   delete from schema_migrations where version = 20261218181249;
set local lock_timeout = '500ms';

create function file_text_search_items_queue() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    insert into search_items_queue (kind, item_id) values ('document', old.artifact_id::text);
    return null;
  end if;
  if tg_op = 'UPDATE' and new.state is not distinct from old.state and new.text is not distinct from old.text then
    return null;
  end if;
  insert into search_items_queue (kind, item_id) values ('document', new.artifact_id::text);
  return null;
end
$$;

create trigger file_text_search_items_queue
  after insert or delete or update on file_text
  for each row execute function file_text_search_items_queue();
