-- 20261229151922_file_text_search_items_queue.up.sql — owes the search table (20261201082431's
-- search_items) the item of each file whose file text changes (20261224024523's file_text), as
-- 20261201082432 owes it each document whose document_search row changes.
--
-- The trigger. file_text_search_items_queue runs after each insert or delete of a file_text row and
-- after each update that names its state or its text, and queues the file as a document item
-- (search_items_queue, kind 'document'). The search items worker (store.DrainSearchItemsQueueIn) then
-- reads the file through a source of its own, after the one that reads a document: a row in state
-- text writes the item, and any other state, or no row, deletes it. The queue's own trigger notifies
-- dispatch_events (20261222175301), so the same row wakes the file text extractor
-- (api.RunFileTextExtractor) for a version that owes its text. A new version of a file whose text is
-- still owed leaves the row's state and text as they are and names both, so it queues the file too:
-- without that nothing would wake the extractor. A claim of the extractor's names neither column and
-- queues nothing.
--
-- The files whose text was written before this trigger are not queued here: there may be thousands
-- of them, each up to 1 MiB of text, and the worker writes the queue oldest first under the lock
-- every search write waits for. The extractor's backlog lane finds the text files the search table
-- lacks at each start, once every live process serves its build, and owes them in
-- file_text_search_owed (store.OweFileSearchItemsMissing), from which it queues one at a time.
-- file_text_search_owed has no foreign key, so creating it locks no other table: an artifact deleted
-- before its item is queued leaves a row the lane queues and the worker reads as gone.
--
-- file_text_backlog_turn, one row, is the turn the backlog lanes of every process share: a lane runs
-- a batch only once next_at has passed and it has work, sets it ahead while the batch runs, and then
-- sets it the batch's pause ahead where it still holds it (store.RunFileTextBacklogTurn). So the
-- backlog's share of the search items lock is the same with two app pods as with one, and a lane with
-- no work writes nothing.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on file_text, which waits for the file text
-- writes in flight and holds every later one until this transaction commits; this migration reads
-- and writes no row of another table. lock_timeout is half a second, below deadlock_timeout, as
-- 20261201082432_search_items_queue's header gives the reason for.
--
-- The way back is an image rollback alone. The release before reads no file item: its worker
-- deletes the item of a file whose queue row it takes, as it does during the roll forward while both
-- builds serve, and it reads neither new table. To drop it by hand:
--   drop trigger file_text_search_items_queue on file_text;
--   drop function file_text_search_items_queue();
--   drop table file_text_search_owed;
--   drop table file_text_backlog_turn;
--   delete from schema_migrations where version = 20261229151922;
set local lock_timeout = '500ms';

create function file_text_search_items_queue() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    insert into search_items_queue (kind, item_id) values ('document', old.artifact_id::text);
  else
    insert into search_items_queue (kind, item_id) values ('document', new.artifact_id::text);
  end if;
  return null;
end
$$;

alter function public.file_text_search_items_queue() security definer;
alter function public.file_text_search_items_queue() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.file_text_search_items_queue() from public;

create trigger file_text_search_items_queue
  after insert or delete or update of state, text on file_text
  for each row execute function file_text_search_items_queue();

create table file_text_search_owed (
  artifact_id uuid primary key
);

create table file_text_backlog_turn (
  one boolean primary key default true check (one),
  next_at timestamptz not null default now()
);

insert into file_text_backlog_turn default values;

grant select (artifact_id) on public.file_text_search_owed to dispatch_reader;
grant select (one, next_at) on public.file_text_backlog_turn to dispatch_reader;
