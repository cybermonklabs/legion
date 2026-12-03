-- 20261116140000_item_block_nodes.up.sql
--
-- Side tables of each item block's and item block-ref's node address, keeping zero ACCESS
-- EXCLUSIVE lock on any of the six held tables (comment_blocks, message_blocks, ask_blocks,
-- comment_block_refs, message_block_refs, ask_block_refs) or on graph_nodes:
--   node_kind      the `kind` of the row's node in graph_nodes, block (graphstore.KindBlock): the
--                  closed supertag list holds no comment_block, message_block or ask_block, so an
--                  item's block is a block node like a document's.
--   node_address   its `id` there, the block's node id, `<item kind>/<item uuid>#<block id>`,
--                  which the parent row's node_id (a block row) or from_node (a link row) holds.
--
-- Presence of a row here is the parent row's marker. A block row whose key sits in its side table
-- is one whose writer stated the block in the store - its node and its part_of to the comment,
-- message or ask it is a block of - and a link row whose key sits in its side table is one whose
-- writer stated that link as a tuple out of the block's node (refs.IndexItem, refs.PlanAskParts),
-- so graph_edges answers both from the tuples (migration 20261126045003). A row an older build
-- writes during a roll holds no row here, and its old arm answers it until the backfill takes it
-- once.
--
-- Every parent foreign key cascades on delete and is not deferrable, since writers insert the
-- parent row before the side-table row in the same transaction. Each foreign key to graph_nodes is
-- not deferrable, so Postgres checks it inside the insert into the side table and the block's node
-- is written before the row that names it.
--
-- Six matching owed-queue tables (*_block_nodes_owed, *_block_ref_nodes_owed) and after-insert
-- triggers queue rows inserted by a build before this release (where dispatch.store_marker_writer
-- is not `on`), so the block-index tick's catch-up reads only owed rows through each queue's
-- primary key instead of scanning the six parent tables whole (graphcensus's rollPasses,
-- blocksQueued, linksQueued).
--
-- Creating these empty tables, their indexes, and their triggers takes SHARE ROW EXCLUSIVE on the
-- six parent tables and graph_nodes for the foreign keys and trigger catalogue writes, and ZERO
-- ACCESS EXCLUSIVE on any existing table. Half a second bounds any lock wait, shorter than
-- deadlock_timeout (1 s by default), so a conflict fails with 55P03 having applied nothing and the
-- runner applies it again (pgmigrate.LockTimeoutAttempts).
set local lock_timeout = '500ms';

create table comment_block_nodes (
  comment_id uuid not null,
  block_id text not null,
  node_kind text not null,
  node_address text not null,
  primary key (comment_id, block_id),
  foreign key (comment_id, block_id) references comment_blocks (comment_id, block_id) on delete cascade,
  constraint comment_block_nodes_node foreign key (node_kind, node_address) references graph_nodes (kind, id)
);
create index comment_block_nodes_address on comment_block_nodes (node_kind, node_address);

create table message_block_nodes (
  message_id uuid not null,
  block_id text not null,
  node_kind text not null,
  node_address text not null,
  primary key (message_id, block_id),
  foreign key (message_id, block_id) references message_blocks (message_id, block_id) on delete cascade,
  constraint message_block_nodes_node foreign key (node_kind, node_address) references graph_nodes (kind, id)
);
create index message_block_nodes_address on message_block_nodes (node_kind, node_address);

create table ask_block_nodes (
  ask_id uuid not null,
  block_id text not null,
  node_kind text not null,
  node_address text not null,
  primary key (ask_id, block_id),
  foreign key (ask_id, block_id) references ask_blocks (ask_id, block_id) on delete cascade,
  constraint ask_block_nodes_node foreign key (node_kind, node_address) references graph_nodes (kind, id)
);
create index ask_block_nodes_address on ask_block_nodes (node_kind, node_address);

create table comment_block_ref_nodes (
  comment_id uuid not null,
  block_id text not null,
  to_kind text not null,
  to_id text not null,
  kind text not null,
  node_kind text not null,
  node_address text not null,
  primary key (comment_id, block_id, to_kind, to_id, kind),
  foreign key (comment_id, block_id, to_kind, to_id, kind) references comment_block_refs (comment_id, block_id, to_kind, to_id, kind) on delete cascade,
  constraint comment_block_ref_nodes_node foreign key (node_kind, node_address) references graph_nodes (kind, id)
);
create index comment_block_ref_nodes_address on comment_block_ref_nodes (node_kind, node_address);

create table message_block_ref_nodes (
  message_id uuid not null,
  block_id text not null,
  to_kind text not null,
  to_id text not null,
  kind text not null,
  node_kind text not null,
  node_address text not null,
  primary key (message_id, block_id, to_kind, to_id, kind),
  foreign key (message_id, block_id, to_kind, to_id, kind) references message_block_refs (message_id, block_id, to_kind, to_id, kind) on delete cascade,
  constraint message_block_ref_nodes_node foreign key (node_kind, node_address) references graph_nodes (kind, id)
);
create index message_block_ref_nodes_address on message_block_ref_nodes (node_kind, node_address);

create table ask_block_ref_nodes (
  ask_id uuid not null,
  block_id text not null,
  to_kind text not null,
  to_id text not null,
  kind text not null,
  node_kind text not null,
  node_address text not null,
  primary key (ask_id, block_id, to_kind, to_id, kind),
  foreign key (ask_id, block_id, to_kind, to_id, kind) references ask_block_refs (ask_id, block_id, to_kind, to_id, kind) on delete cascade,
  constraint ask_block_ref_nodes_node foreign key (node_kind, node_address) references graph_nodes (kind, id)
);
create index ask_block_ref_nodes_address on ask_block_ref_nodes (node_kind, node_address);

-- kept for one release: inbox-roll-catch-up
create table comment_block_nodes_owed (
  comment_id uuid not null,
  block_id text not null,
  primary key (comment_id, block_id),
  foreign key (comment_id, block_id) references comment_blocks (comment_id, block_id) on delete cascade
);

-- kept for one release: inbox-roll-catch-up
create table message_block_nodes_owed (
  message_id uuid not null,
  block_id text not null,
  primary key (message_id, block_id),
  foreign key (message_id, block_id) references message_blocks (message_id, block_id) on delete cascade
);

-- kept for one release: inbox-roll-catch-up
create table ask_block_nodes_owed (
  ask_id uuid not null,
  block_id text not null,
  primary key (ask_id, block_id),
  foreign key (ask_id, block_id) references ask_blocks (ask_id, block_id) on delete cascade
);

-- kept for one release: inbox-roll-catch-up
create table comment_block_ref_nodes_owed (
  comment_id uuid not null,
  block_id text not null,
  to_kind text not null,
  to_id text not null,
  kind text not null,
  primary key (comment_id, block_id, to_kind, to_id, kind),
  foreign key (comment_id, block_id, to_kind, to_id, kind) references comment_block_refs (comment_id, block_id, to_kind, to_id, kind) on delete cascade
);

-- kept for one release: inbox-roll-catch-up
create table message_block_ref_nodes_owed (
  message_id uuid not null,
  block_id text not null,
  to_kind text not null,
  to_id text not null,
  kind text not null,
  primary key (message_id, block_id, to_kind, to_id, kind),
  foreign key (message_id, block_id, to_kind, to_id, kind) references message_block_refs (message_id, block_id, to_kind, to_id, kind) on delete cascade
);

-- kept for one release: inbox-roll-catch-up
create table ask_block_ref_nodes_owed (
  ask_id uuid not null,
  block_id text not null,
  to_kind text not null,
  to_id text not null,
  kind text not null,
  primary key (ask_id, block_id, to_kind, to_id, kind),
  foreign key (ask_id, block_id, to_kind, to_id, kind) references ask_block_refs (ask_id, block_id, to_kind, to_id, kind) on delete cascade
);

-- kept for one release: inbox-roll-catch-up
create function comment_block_nodes_owed_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    insert into public.comment_block_nodes_owed (comment_id, block_id)
    values (new.comment_id, new.block_id) on conflict do nothing;
  end if;
  return null;
end;
$$;

-- kept for one release: inbox-roll-catch-up
create function message_block_nodes_owed_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    insert into public.message_block_nodes_owed (message_id, block_id)
    values (new.message_id, new.block_id) on conflict do nothing;
  end if;
  return null;
end;
$$;

-- kept for one release: inbox-roll-catch-up
create function ask_block_nodes_owed_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    insert into public.ask_block_nodes_owed (ask_id, block_id)
    values (new.ask_id, new.block_id) on conflict do nothing;
  end if;
  return null;
end;
$$;

-- kept for one release: inbox-roll-catch-up
create function comment_block_ref_nodes_owed_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    insert into public.comment_block_ref_nodes_owed (comment_id, block_id, to_kind, to_id, kind)
    values (new.comment_id, new.block_id, new.to_kind, new.to_id, new.kind) on conflict do nothing;
  end if;
  return null;
end;
$$;

-- kept for one release: inbox-roll-catch-up
create function message_block_ref_nodes_owed_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    insert into public.message_block_ref_nodes_owed (message_id, block_id, to_kind, to_id, kind)
    values (new.message_id, new.block_id, new.to_kind, new.to_id, new.kind) on conflict do nothing;
  end if;
  return null;
end;
$$;

-- kept for one release: inbox-roll-catch-up
create function ask_block_ref_nodes_owed_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    insert into public.ask_block_ref_nodes_owed (ask_id, block_id, to_kind, to_id, kind)
    values (new.ask_id, new.block_id, new.to_kind, new.to_id, new.kind) on conflict do nothing;
  end if;
  return null;
end;
$$;

-- kept for one release: inbox-roll-catch-up
create trigger comment_block_nodes_owed after insert on comment_blocks
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function comment_block_nodes_owed_by_older_writer();

-- kept for one release: inbox-roll-catch-up
create trigger message_block_nodes_owed after insert on message_blocks
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function message_block_nodes_owed_by_older_writer();

-- kept for one release: inbox-roll-catch-up
create trigger ask_block_nodes_owed after insert on ask_blocks
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function ask_block_nodes_owed_by_older_writer();

-- kept for one release: inbox-roll-catch-up
create trigger comment_block_ref_nodes_owed after insert on comment_block_refs
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function comment_block_ref_nodes_owed_by_older_writer();

-- kept for one release: inbox-roll-catch-up
create trigger message_block_ref_nodes_owed after insert on message_block_refs
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function message_block_ref_nodes_owed_by_older_writer();

-- kept for one release: inbox-roll-catch-up
create trigger ask_block_ref_nodes_owed after insert on ask_block_refs
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function ask_block_ref_nodes_owed_by_older_writer();
