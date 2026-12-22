-- 20261109013400_graph_store.up.sql
-- replaces: 20261109013400_graph_store.up.sql sha256:150a742994aab3335efb35ead71bad287b5d5b1d8b80d6a6909334f2168835f9
--
-- The node and tuple store. A node is a thing Dispatch holds; a tuple is one fact stated about
-- it at one moment, by one writer, caused by one event. Nothing updates a tuple and nothing
-- deletes one: a relation that ends is a second tuple with `asserted` false, and an attribute
-- that changes is a second tuple carrying the new value. The tables Dispatch reads stay where
-- they are. A table whose things this store comes to hold becomes their projection, as
-- document_blocks, block_refs and comments do (20261109022248) and going_requests does for a run
-- (api's going.go).
--
-- `source_event` holds an `events.id` and is `not null`. It holds 0 for a write no event
-- recorded, the one sentinel this store has: `events.id` is a `bigserial` (`0001_init.up.sql`),
-- so no event ever carries 0, and the value reads as "no event recorded this write".
--
-- `to_kind = 'value'` marks an attribute: `to_id` then holds the value itself rather than an
-- address, and a value has no length bound (a block's text is one). A btree key is bounded at
-- about 2,704 bytes on an 8 KiB page and an insert over that bound fails the statement, so no
-- index below keys a column that may hold a value. The two read indexes that carry `to_id` are
-- partial on `to_kind <> 'value'`, and the index that serves an attribute read keys the node and
-- the attribute name alone. A read of a current value binds `to_kind = 'value'`, so the planner
-- takes `graph_tuples_values` for it.
--
-- Four read indexes, and none keyed on the far end with the near end after it: when this
-- migration shipped, an index keyed that way cost a `delivered_to` tuple 8.1 WAL records where
-- these four cost 6.1. graphstore's current read into one node (CurrentIn) reads
-- `graph_tuples_as_of_in`, which holds a node's inbound tuples by kind.
-- 20261220000107_graph_tuples_current_in adds `graph_tuples_current_in`, keyed on the far end and
-- then the near end under a partial predicate; the edge read into a node and the backlink counts
-- (refs' currentRelations) can take it where the planner proves that predicate from their
-- literals, and read `graph_tuples_as_of_in` otherwise. `graph_tuples_current` leaves
-- `delivered_to` out too, the one kind written once for every delivery: a read of it out of a
-- node takes `graph_tuples_as_of_out`, and every other current read out of one node walks
-- `graph_tuples_current` where its own predicate proves that kind absent.
--
-- Neither table is partitioned. A marked single-statement CREATE INDEX CONCURRENTLY builds an
-- index without holding off ordinary table writes; internal/dispatch/store/README.md owns its
-- admitted shape. A
-- range-partitioned log would prune nothing, because a current read out of a node constrains no
-- `seq`, and PostgreSQL refuses a default partition on a hash-partitioned table.
-- replaces: 20261109013400_graph_store.up.sql sha256:dc9850be5c749161ff06f5ff38b7af3c9ea736cdd240b41fb1b03e0dcfc5158b
-- replaces: 20261109013400_graph_store.up.sql sha256:e4ef646605d4f42ad68526f49afc559f1fdd5c381f441b60acafd2cc566593d8

create table graph_nodes (
  kind text not null,
  id text not null,
  supertag text not null,
  visibility text not null,
  state text not null,
  attributes jsonb not null default '{}',
  made_at timestamptz not null,
  made_by jsonb not null,
  source_event bigint not null,
  primary key (kind, id)
);

create index graph_nodes_supertag on graph_nodes (supertag, kind, id);

create table graph_tuples (
  seq bigserial primary key,
  from_kind text not null,
  from_id text not null,
  kind text not null,
  to_kind text not null,
  to_id text not null,
  at timestamptz not null,
  who jsonb not null,
  source_event bigint not null,
  legacy_source_seq bigint,
  asserted boolean not null default true
);

-- The repeat keys. One event states one fact once, so a writer that is retried appends the same
-- row again and `on conflict do nothing` drops it. Both are partial on `source_event <> 0`: at
-- the sentinel there is no event to state a fact twice, and a document re-indexed again and
-- again would otherwise lose the second retraction of one `part_of`.
--
-- Both keys carry the far end, because the far end is part of the fact the tuple states: for a
-- relation it is the address the tuple points at, and for an attribute it is the value itself.
-- A key that left the value out would hold one event to one value of one attribute of one node,
-- and a transaction that stated an attribute and then moved it under the same event would have
-- its second value dropped by `do nothing` and never know - the row would hold the last value
-- and the log the first, which is the divergence these tables exist to rule out. The value key
-- carries `md5(to_id)` rather than `to_id` because a value has no length bound and a btree key
-- is bounded at about 2,704 bytes on an 8 KiB page: the digest is the same width for a value of
-- any size, so a three-kilobyte block of text is still writable, while two different values
-- under one event stop colliding. A relation's `to_id` is an address and goes in whole.
create unique index graph_tuples_once on graph_tuples (from_kind, from_id, kind, to_kind, to_id, source_event, asserted)
  where to_kind <> 'value' and source_event <> 0;
create unique index graph_tuples_value_once on graph_tuples (from_kind, from_id, kind, md5(to_id), source_event, asserted)
  where to_kind = 'value' and source_event <> 0;

-- The read indexes.
create index graph_tuples_current on graph_tuples (from_kind, from_id, kind, to_kind, to_id, seq desc)
  where to_kind <> 'value' and kind <> 'delivered_to';
create index graph_tuples_values on graph_tuples (from_kind, from_id, kind, seq desc)
  where to_kind = 'value';
create index graph_tuples_as_of_out on graph_tuples (from_kind, from_id, kind, at desc, seq desc);
create index graph_tuples_as_of_in on graph_tuples (to_kind, to_id, kind, at desc, seq desc)
  where to_kind <> 'value';
