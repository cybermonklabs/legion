-- 20261201082432_search_items_queue.up.sql — the queue of items whose row in 20261201082431's
-- search_items is owed a write, and the six triggers that fill it (INFRA-7142).
--
-- No person's write waits on search_items (INFRA-7142's RT2). So a write of an item does not
-- write that table: the trigger on the item's table writes at most one row here (two where an
-- update moves an issue's key, below), inside the person's transaction, and the worker
-- (store.DrainSearchItemsQueue, which the server runs every second) takes the rows in its own
-- transaction, reads each item's current row from the live tables, and writes the item's row of
-- search_items, or deletes it where the item is gone or no longer searched. The fill
-- (store.FillSearchItems) reads every item once; a write made while it runs is queued here like
-- any other, so the worker writes it after the fill has passed the item, and no write of the
-- fill's time is lost.
--
-- Each trigger is at most one insert and reads no row: the item's kind and id are in the row the
-- trigger was handed. An update that moves an issue's key queues the old key and the new one in
-- that one insert, so the worker deletes the one row and writes the other. A message is an item
-- only on an issue (the message arm joins issues), so a message with no issue_key - a direct
-- message, or a broadcast's copy to each recipient, which api/broadcasts.go inserts one per
-- recipient in one transaction - queues nothing; a delete queues where the old row had an issue,
-- an insert where the new row has one, and an update where either has one, so a message moved
-- off its issue queues the row the worker deletes. No trigger notifies anyone: inside a person's
-- transaction the trigger writes at most its queue row and nothing else, and the worker finds the
-- row by its own poll.
--
-- No foreign key, as 20261101182508's queue has none: a `references` makes the pre-deploy census
-- size the table it points at (internal/pgmigrate/touched.go), and a key to an item would refuse
-- the row the item's delete queues, which is the row that takes the item out of search_items.
--
-- The columns each trigger fires on. An insert and a delete carry no column list, since each one
-- adds or removes an item. An update fires on the columns a row of search_items is read from, so
-- the event broker's update of issues.last_seq and artifacts.last_seq on every event, an issue's
-- status, and its updated_at queue nothing:
--
--   - issues: key, title, search and project_key. search because a new version of an issue's
--     spec reaches the issue through artifact_versions_issues_search's `update issues set search
--     = ...` (20261124034909), which names search alone, and the spec is part of the issue's text.
--   - artifacts: name, slug, kind, project_key, issue_key, ref_key and created_by. kind because a
--     document turned image is no longer searched, and its row has to go.
--   - document_search: every write. 20261101182454's trigger upserts its row inside each version
--     write that holds markdown, so a new version of a document is a write here, and the removal
--     of a document deletes it (api/artifact_removal.go).
--   - comments: body, search, edited_at, issue_key, artifact_id and author.
--   - asks: question, options, answer, search, edited_at, issue_key, artifact_id,
--     block_artifact_id and author. answer is the one column an answer's transition names besides
--     state (`update asks set state = 'answered', answer = ...`, 20261117025902's header).
--   - messages: body, search, edited_at, issue_key and author.
--
-- No trigger on graph_nodes: search_items holds no copy of who may see an item, so a change of
-- who may see one writes nothing.
--
-- Six triggers in one migration, in a fixed order - artifacts, asks, comments, issues, messages,
-- then document_search, which is 20261101182522's order with artifacts ahead of it - so that one
-- transaction takes the six locks in one window instead of six migrations taking one each, and
-- the tables both migrations lock are locked in one order. It can still deadlock with a live
-- writer that writes two of these tables in the other order, as 20261101182522's header sets out
-- (a version write takes document_search's lock and then issues'), and the lock_timeout below is
-- that header's answer, kept here for the same reason: half a second, shorter than
-- deadlock_timeout, makes this migration give up first, with 55P03 and having applied nothing,
-- and the runner applies it again (pgmigrate.LockTimeoutAttempts in the same boot, then at the
-- next boot). `create trigger` takes SHARE ROW EXCLUSIVE on its table: a read is not held, every
-- write of that table waits for the commit, and the migration waits for the writes already in
-- flight, for that half second.
--
-- The pre-deploy census exempts the migration from its table-size limit because every statement
-- in it is a set, a create table, a create function or a create trigger
-- (internal/pgmigrate/exempt.go, tableSizeExemption): none of them reads a row, so the time it
-- holds its locks does not grow with any of the six tables, and the exemption is per migration,
-- not per table.
--
-- The table and the four functions come first and the triggers after, because creating a new
-- table or a plpgsql function writes the catalog and locks no existing table, so the lock window
-- is the six create trigger statements alone. The artifacts, asks and comments triggers share one
-- function, which takes the item's kind from the trigger's argument (refs_forms_owe's shape,
-- 20261117025900); the issues, messages and document_search triggers each have their own.
set local lock_timeout = '500ms';

create table search_items_queue (
  -- The order the writes were queued in, which is the order the worker takes them in.
  id bigserial primary key,
  kind text not null check (kind in ('issue', 'document', 'comment', 'ask', 'message')),
  -- The id search_items keys the item by: an issue's key, and the uuid of a document's
  -- artifact, a comment, an ask or a message, as text.
  item_id text not null
);

-- The trigger function of the artifacts, asks and comments triggers, whose item is keyed by the
-- row's own id: the item's kind is the trigger's argument.
create or replace function search_items_queue_by_id() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    insert into search_items_queue (kind, item_id) values (tg_argv[0], old.id::text);
  else
    insert into search_items_queue (kind, item_id) values (tg_argv[0], new.id::text);
  end if;
  return null;
end $$;

create or replace function issues_search_items_queue() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    insert into search_items_queue (kind, item_id) values ('issue', old.key);
  elsif tg_op = 'UPDATE' and old.key <> new.key then
    insert into search_items_queue (kind, item_id) values ('issue', old.key), ('issue', new.key);
  else
    insert into search_items_queue (kind, item_id) values ('issue', new.key);
  end if;
  return null;
end $$;

create or replace function messages_search_items_queue() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    if old.issue_key is not null then
      insert into search_items_queue (kind, item_id) values ('message', old.id::text);
    end if;
  elsif tg_op = 'INSERT' then
    if new.issue_key is not null then
      insert into search_items_queue (kind, item_id) values ('message', new.id::text);
    end if;
  elsif old.issue_key is not null or new.issue_key is not null then
    insert into search_items_queue (kind, item_id) values ('message', new.id::text);
  end if;
  return null;
end $$;

create or replace function document_search_items_queue() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    insert into search_items_queue (kind, item_id) values ('document', old.artifact_id::text);
  else
    insert into search_items_queue (kind, item_id) values ('document', new.artifact_id::text);
  end if;
  return null;
end $$;

create trigger artifacts_search_items_queue
  after insert or delete or update of name, slug, kind, project_key, issue_key, ref_key, created_by on artifacts
  for each row execute function search_items_queue_by_id('document');
create trigger asks_search_items_queue
  after insert or delete or update of question, options, answer, search, edited_at, issue_key, artifact_id, block_artifact_id, author on asks
  for each row execute function search_items_queue_by_id('ask');
create trigger comments_search_items_queue
  after insert or delete or update of body, search, edited_at, issue_key, artifact_id, author on comments
  for each row execute function search_items_queue_by_id('comment');
create trigger issues_search_items_queue
  after insert or delete or update of key, title, search, project_key on issues
  for each row execute function issues_search_items_queue();
create trigger messages_search_items_queue
  after insert or delete or update of body, search, edited_at, issue_key, author on messages
  for each row execute function messages_search_items_queue();
create trigger document_search_items_queue
  after insert or delete or update on document_search
  for each row execute function document_search_items_queue();
