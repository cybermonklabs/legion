-- 20261201082432_search_items_queue.up.sql — the queue of items whose row in 20261201082431's
-- search_items is owed a write, and the six triggers that fill it.
--
-- No person's write waits on search_items. So a write of an item does not write that table: the
-- trigger on the item's table writes at most one row here, inside the person's transaction, and
-- the worker (store.DrainSearchItemsQueue, which api.RunSearchItemsWorker runs in every server
-- process) takes the rows in its own transaction, reads each item's current row from the live
-- tables, and writes the item's row of search_items, or deletes it where the item is gone or no
-- longer searched. The fill (store.FillSearchItems) reads every item once; a write made while it
-- runs is queued here like any other, so the worker writes it after the fill has passed the item,
-- and no write of the fill's time is lost.
--
-- Each trigger as this migration creates it is at most one insert of one row and reads no row:
-- the item's kind and id are in the row the trigger was handed. An issue's update queues the key
-- its row holds, which no update changes: no route moves an object (api/project_scope.go), and no
-- statement sets issues.key. A message is an item only on an issue (the message arm joins issues),
-- so a message with no issue_key - a direct message, or a broadcast's copy to each recipient, which
-- api/broadcasts.go inserts one per recipient in one transaction - queues nothing; a delete queues
-- where the old row had an issue, an insert where the new row has one, and an update where either
-- has one, so a message moved off its issue queues the row the worker deletes. Since 20261203165018
-- the messages trigger's function also runs question_owner_bump on a message's delete or move
-- between issues, which reads and writes question_owner_revisions. No trigger this migration
-- creates notifies anyone: inside a person's transaction a trigger writes at most its queue row
-- and, for the messages trigger, those owner revisions, so at this release the worker found the
-- queue row by its own poll each second. Since 20261222175301_search_items_queue_notify, a
-- statement that queues a row notifies dispatch_events at its commit through a statement trigger
-- on search_items_queue, and the worker waits on that channel between its passes, at most one
-- pass each api's searchItemsWorkerGap (api.RunSearchItemsWorker).
--
-- No foreign key, as 20261101182508's queue has none: a key to an item would refuse
-- the row the item's delete queues, which is the row that takes the item out of search_items.
--
-- The columns each trigger fires on. An insert and a delete carry no column list, since each one
-- adds or removes an item. An update fires on the columns a row of search_items is read from, so
-- the event broker's update of issues.last_seq and artifacts.last_seq on every event, an issue's
-- status, and its updated_at queue nothing:
--
--   - issues: title, search and project_key. search because a new version of an issue's spec
--     reaches the issue through artifact_versions_issues_search's `update issues set search =
--     ...` (20261124034909), which names search alone, and the spec is part of the issue's text.
--   - artifacts: name, slug, kind, project_key, issue_key, ref_key and created_by. kind because a
--     Markdown upload under the name of an issue's role document turns a file or an image into
--     that document (api/artifacts.go), which is searched from then on; no write turns a document
--     into another kind.
--   - document_search: every write. 20261101182454's trigger upserts its row inside each version
--     write that holds markdown, so a new version of a document is a write here. At this release
--     the removal of a document deleted the row (api/artifact_removal.go).
--   - comments: body, search, edited_at, issue_key, artifact_id and author.
--   - asks: question, options, answer, search, edited_at, issue_key, artifact_id,
--     block_artifact_id and author. answer is the one column of this list that an answer's
--     transition names; the transition (asks.Settled.Queue) sets state, answer and resolution.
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
-- and the runner retries within its shared run budget (internal/pgmigrate/doc.go).
-- `create trigger` takes SHARE ROW EXCLUSIVE on its table: a read is not held, every
-- write of that table waits for the commit, and the migration waits for the writes already in
-- flight, for that half second.
--
-- Each statement is a set, a create table, a create function or a create trigger.
-- None reads a row, so the time it holds its locks does not grow with any of the six tables.
--
-- The table and the four functions come first and the triggers after, because creating a new
-- table or a plpgsql function writes the catalog and locks no existing table, so the lock window
-- is the six create trigger statements alone. The artifacts, asks and comments triggers share one
-- function, which takes the item's kind from the trigger's argument (refs_forms_owe's shape,
-- 20261117025900); the issues, messages and document_search triggers each have their own.
-- replaces: 20261201082432_search_items_queue.up.sql sha256:2363c25ac430b559eb2e6a200062f7d980b04167de1e35222038bdfef654ece1
-- replaces: 20261201082432_search_items_queue.up.sql sha256:372c7f31fc5992bf6b0755d17af4a060898f8d249814156a3bcfd12c0d3fab90
-- replaces: 20261201082432_search_items_queue.up.sql sha256:03464928f3e9766676ab53dce092cd5b2a29a2099ef474af697360abdfddfdd9
-- replaces: 20261201082432_search_items_queue.up.sql sha256:61297d7d67e0fa61d8db546ba8c523cb812115af771eb14184ae908c4c3a1c8b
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
  after insert or delete or update of title, search, project_key on issues
  for each row execute function issues_search_items_queue();
create trigger messages_search_items_queue
  after insert or delete or update of body, search, edited_at, issue_key, author on messages
  for each row execute function messages_search_items_queue();
create trigger document_search_items_queue
  after insert or delete or update on document_search
  for each row execute function document_search_items_queue();
