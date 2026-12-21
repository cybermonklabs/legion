-- 20261220195456_file_text_search_items_queue.up.sql
--
-- Owes the search table (20261201082431's search_items) the item of each file whose file text
-- changes (20261221053011's file_text), as 20261201082432 owes it each document whose
-- document_search row changes (INFRA-9261 R1, R3).
--
-- file_text_search_items_queue runs after each insert or delete of a file_text row, and after each
-- update that changes its state or its text, and queues the file as a document item
-- (search_items_queue, kind 'document'). The worker (store.DrainSearchItemsQueue) then reads the
-- file through the document source (store.searchItemSources): a row in state text writes the item,
-- and any other state, or no row, deletes it. An update of the claim alone (claimed_at, failures)
-- queues nothing: the extractor claims each owed row every time it reads it.
--
-- The files whose text a release without this trigger wrote (an upload, or the extractor over the
-- files stored before 20261221053013) are owed their item in file_text_search_owed, once, after
-- the trigger is created: create trigger holds every write of file_text from then to the commit,
-- so no write falls between the two. They are not queued here: there may be thousands of them,
-- each up to 1 MiB of text, and the worker writes the queue oldest first under the lock every
-- search write waits for, so a person's write would wait behind all of them. The extractor's
-- backlog lane queues them one at a time instead, with the wait and the pause of its own writes
-- (store.QueueOwedFileSearchItem). A file whose text is still owed reaches the table through the
-- trigger when the extractor writes it. So the search items fill does not run again.
--
-- file_text_search_owed has no foreign key, so creating it locks no other table: an artifact
-- deleted before its item is queued leaves a row the lane queues and the worker reads as gone.
-- file_text_backlog_turn, one row, paces the backlog lanes of every process together (below).
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on file_text, which waits for the file text
-- writes in flight and holds every later one until this transaction commits; the insert then reads
-- file_text into the new table, and this migration touches nothing else. lock_timeout is half a
-- second, below deadlock_timeout, as 20261201082432_search_items_queue's header gives the reason
-- for.
--
-- The way back is an image rollback alone: the release before reads no file item, and the worker
-- of the release before deletes a file's item as it reads the artifact through a source that does
-- not name it; it reads no file_text_search_owed. The same deletion happens during the roll
-- forward, while both builds serve: api's RunFileTextExtractor owes such files again once the
-- release before is gone (store.OweFileSearchItemsMissing). To drop it by hand:
--   drop trigger file_text_search_items_queue on file_text;
--   drop function file_text_search_items_queue();
--   drop table file_text_search_owed;
--   drop table file_text_backlog_turn;
--   delete from schema_migrations where version = 20261220195456;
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

create table file_text_search_owed (
  artifact_id uuid primary key
);

insert into file_text_search_owed (artifact_id)
select artifact_id from file_text where state = 'text';

-- file_text_backlog_turn is the one turn the backlog lanes of every process share: a lane runs a
-- batch only once next_at has passed and it has work, sets it ahead while the batch runs, and then
-- sets it the batch's pause ahead where it still holds it (store.TakeFileTextBacklogTurn,
-- store.EndFileTextBacklogTurn). So the backlog's share of the search items lock is the same with
-- two app pods as with one, and a lane with no work writes nothing.
create table file_text_backlog_turn (
  one boolean primary key default true check (one),
  next_at timestamptz not null default now()
);

insert into file_text_backlog_turn default values;
