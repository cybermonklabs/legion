-- 20261116150000_store_marker_writer.up.sql
--
-- A row this release marks keeps its marker only while this release's writer is the one that
-- writes it. The node pair (node_kind, node_address) of an attempt row (migration 20261116102800)
-- and the side-table row of an item's block and link rows (20261116140000) say the row's writer
-- stated what the row holds in the node and tuple store, in the transaction that wrote it. An
-- insert a build of the release before this one makes names no node, so its row is answered by its
-- old arm, and the backfill takes it once. An update that build makes is the same: it writes the
-- row's columns and states nothing in the store - a send's state, envelope_id and claimed_at, a
-- reply's reply_id, a restored block's position - yet left alone it would keep the marker, and the
-- node would go on saying what the row no longer does, a difference no backfill reads, since the
-- backfill walks only the rows that name no node and nothing reconciles a marked one (R9). So an
-- update that build makes unmarks the row: it returns to its old arm, and the backfill takes it
-- again, the same contract as an insert that build makes. A restored block is the case that shows
-- it: the release before this one restores a removed block by an upsert that moves its position
-- and leaves its side-table row as it was, over a node this release stated gone, and only this
-- unmarking has its old arm answer the row's part_of rather than neither arm.
--
-- The writer generation is a session setting:
--   dispatch.store_marker_writer   `on` on every connection of this release's pool, a startup
--                                  parameter the pool sets (store.StoreMarkerWriterSetting), so it
--                                  holds for the connection's whole life. A build of the release
--                                  before this one never sets it.
-- On comment_deliveries and message_deliveries, whose node pair sits on the row itself, a BEFORE
-- UPDATE trigger clears (node_kind, node_address) where the setting is not `on`, changing only the
-- row the update writes and writing no row of its own. On the six item block and block-ref tables
-- (comment_blocks, message_blocks, ask_blocks, comment_block_refs, message_block_refs and
-- ask_block_refs), whose node pair sits in the six side tables of migration 20261116140000, an
-- AFTER UPDATE trigger deletes the updated row's key from its side table where the setting is not
-- `on`, and queues that key in its matching owed-queue table so the block-index tick's catch-up
-- sees it without scanning the parent table whole. Every update of this release passes the WHEN
-- by, so it pays no trigger function call.
-- The other markers of this release - a comment's row of comment_tuples_stored, ref_tuples_stored,
-- message_nodes and an ask's row of ask_tuples_stored - each mark facts of columns no build updates
-- (a comment's and a message's pointers, a refs row's key), or, for an ask, sit in a table no build
-- before this one writes, at a moment an answer an older build writes is told apart by
-- (20261116140001), so none of them takes the trigger.
--
-- The read-state tables and user_threads' marked_version and marked_seq take the same treatment
-- (migrations 20261116170000 and 20261116160000): a trigger of their own before each update,
-- clearing their marker where the setting is not `on`, through a function of their marker's shape
-- beside this one.
--
-- `create or replace function` takes no lock on any table. `create trigger` takes SHARE ROW
-- EXCLUSIVE on its table for the catalog write, which blocks that table's writers and no reader,
-- and the migration holds each table's until it commits, so it holds the first table's while it
-- waits for the next. A write of the release still serving takes these tables in another order - a
-- comment write inserts its attempts and then its blocks - so the two can each hold what the other
-- waits for. Half a second, shorter than deadlock_timeout (1 s by default), makes this migration
-- give up first: it fails with 55P03 having applied nothing, the write finishes, and the runner
-- applies it again (pgmigrate.LockTimeoutAttempts). No row is read or rewritten, and the census
-- answers 0.
set local lock_timeout = '500ms';

-- kept for one release: older-writer-unmark
create or replace function store_marker_unmarked_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    new.node_kind := null;
    new.node_address := null;
  end if;
  return new;
end;
$$;

-- kept for one release: older-writer-unmark
create or replace function comment_block_nodes_unmarked_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    delete from public.comment_block_nodes
    where comment_id = new.comment_id and block_id = new.block_id;
    insert into public.comment_block_nodes_owed (comment_id, block_id)
    values (new.comment_id, new.block_id) on conflict do nothing;
  end if;
  return null;
end;
$$;

-- kept for one release: older-writer-unmark
create or replace function message_block_nodes_unmarked_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    delete from public.message_block_nodes
    where message_id = new.message_id and block_id = new.block_id;
    insert into public.message_block_nodes_owed (message_id, block_id)
    values (new.message_id, new.block_id) on conflict do nothing;
  end if;
  return null;
end;
$$;

-- kept for one release: older-writer-unmark
create or replace function ask_block_nodes_unmarked_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    delete from public.ask_block_nodes
    where ask_id = new.ask_id and block_id = new.block_id;
    insert into public.ask_block_nodes_owed (ask_id, block_id)
    values (new.ask_id, new.block_id) on conflict do nothing;
  end if;
  return null;
end;
$$;

-- kept for one release: older-writer-unmark
create or replace function comment_block_ref_nodes_unmarked_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    delete from public.comment_block_ref_nodes
    where comment_id = new.comment_id and block_id = new.block_id
      and to_kind = new.to_kind and to_id = new.to_id and kind = new.kind;
    insert into public.comment_block_ref_nodes_owed (comment_id, block_id, to_kind, to_id, kind)
    values (new.comment_id, new.block_id, new.to_kind, new.to_id, new.kind) on conflict do nothing;
  end if;
  return null;
end;
$$;

-- kept for one release: older-writer-unmark
create or replace function message_block_ref_nodes_unmarked_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    delete from public.message_block_ref_nodes
    where message_id = new.message_id and block_id = new.block_id
      and to_kind = new.to_kind and to_id = new.to_id and kind = new.kind;
    insert into public.message_block_ref_nodes_owed (message_id, block_id, to_kind, to_id, kind)
    values (new.message_id, new.block_id, new.to_kind, new.to_id, new.kind) on conflict do nothing;
  end if;
  return null;
end;
$$;

-- kept for one release: older-writer-unmark
create or replace function ask_block_ref_nodes_unmarked_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    delete from public.ask_block_ref_nodes
    where ask_id = new.ask_id and block_id = new.block_id
      and to_kind = new.to_kind and to_id = new.to_id and kind = new.kind;
    insert into public.ask_block_ref_nodes_owed (ask_id, block_id, to_kind, to_id, kind)
    values (new.ask_id, new.block_id, new.to_kind, new.to_id, new.kind) on conflict do nothing;
  end if;
  return null;
end;
$$;

-- Each trigger's WHEN holds the function's own test, so the function is called only for an update
-- it unmarks, one a build before this one makes. Every update of this release passes the WHEN by,
-- and some write thousands of rows of these tables in one statement - an edit moving every
-- unchanged block of its item, the backfill and the tick naming the nodes of the rows they mark, a
-- refresh of mention claims - where a call of the function for each row it keeps would cost what
-- 20261116160000 measured on user_threads, 3.5 ms of a 999-row update, against a few microseconds
-- for the expression. A trigger's WHEN reads the session's setting as the function does, so the
-- result is the same either way. Each function keeps its own test, so a trigger that calls it
-- without the WHEN still unmarks only an older build's update.
-- kept for one release: older-writer-unmark
create trigger comment_deliveries_store_marker before update on comment_deliveries
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function store_marker_unmarked_by_older_writer();

-- kept for one release: older-writer-unmark
create trigger message_deliveries_store_marker before update on message_deliveries
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function store_marker_unmarked_by_older_writer();

-- kept for one release: older-writer-unmark
create trigger comment_blocks_store_marker after update on comment_blocks
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function comment_block_nodes_unmarked_by_older_writer();

-- kept for one release: older-writer-unmark
create trigger message_blocks_store_marker after update on message_blocks
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function message_block_nodes_unmarked_by_older_writer();

-- kept for one release: older-writer-unmark
create trigger ask_blocks_store_marker after update on ask_blocks
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function ask_block_nodes_unmarked_by_older_writer();

-- kept for one release: older-writer-unmark
create trigger comment_block_refs_store_marker after update on comment_block_refs
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function comment_block_ref_nodes_unmarked_by_older_writer();

-- kept for one release: older-writer-unmark
create trigger message_block_refs_store_marker after update on message_block_refs
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function message_block_ref_nodes_unmarked_by_older_writer();

-- kept for one release: older-writer-unmark
create trigger ask_block_refs_store_marker after update on ask_block_refs
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function ask_block_ref_nodes_unmarked_by_older_writer();
