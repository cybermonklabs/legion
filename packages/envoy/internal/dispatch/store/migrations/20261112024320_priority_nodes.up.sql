-- replaces: 20261112024320_priority_nodes.up.sql sha256:fe6022681f006c560e751e8bfc1f801bcfde252428a23b3b79fb271d626cb56e
--
-- 20261112024320_priority_nodes.up.sql — the cross-project priority, as a node and its tuples.
--
-- INFRA-2947: a priority is a thing the whole deployment holds rather than a row of one project's
-- board, and work in any project states that it advances one. The two tables are the shape of
-- the node and tuple store of legion/INFRA-1149, less `legacy_source_seq`, which there holds the
-- `source_seq` of the projection row a tuple's write came from (graphstore.Tuple.LegacySourceSeq)
-- and which `graph_edges` reads as an edge's `source_seq`. That store's migration,
-- 20261109013400_graph_store, merged after this one was written, and
-- 20261116015042_graph_nodes_project has since added `project_key` and `parties` to `graph_nodes`.
-- Each column of these tables has a column of the same name and definition in `graph_nodes` or
-- `graph_tuples`, and the store's tables also hold those three.
-- They carry names of their own rather than the store's because, when this was written, tables
-- named `graph_nodes` and `graph_tuples` here would have collided with the store's migration on
-- the day it merged.
--
-- No column names a project. That is what makes a priority cross-project: an issue of any board
-- states `advances` on one, and the priority's node belongs to no project. An `advances` tuple
-- names the issue that states it, and that issue belongs to one project.
--
-- Nothing updates a tuple and nothing deletes one: a relation that ends is a second tuple with
-- `asserted` false, and an attribute that changes is a second tuple carrying the new value. The
-- node row is the projection of its own tuples — `attributes` holds the current title,
-- description, owner and order, and the tuples hold how each of them got there — and one
-- transaction moves both, so a read answers the row and a history answers the log.
--
-- `source_event` holds an `events.id` and is `not null`. It holds 0 for a write no event
-- recorded, which is every write here: the route that writes a priority appends an ownerless
-- `priority.updated` event (`events_one_owner` admits an event with no owner) after these rows
-- are written, so no row here can name its id. `events.id` is a `bigserial`, so no event ever
-- carries 0, and the value reads as "no event recorded this write" (the store's own `NoEvent`).
--
-- `to_kind = 'value'` marks an attribute: `to_id` then holds the value itself rather than an
-- address, and a value has no length bound (a priority's description is one). A btree key is
-- bounded at about 2,704 bytes on an 8 KiB page and an insert over that bound fails the
-- statement, so no index below keys a column that may hold a value. The two indexes that carry
-- `to_id` are partial on `to_kind <> 'value'`. `priority_tuples_values`, partial on
-- `to_kind = 'value'`, keys the node, the attribute name and `seq`, newest first, and not the
-- value. The histories (prioritystore.History, prioritystore.Timeline) bind `to_kind = 'value'`
-- in their attribute leg, so the planner takes that index for it, and the read of a priority's
-- state at a cut (api/issue_queries.go, prioritiesLiveAtCutTerm) binds it too. Read and List take
-- a priority's current values from `priority_nodes.attributes`.
--
-- Two new tables no earlier release names: nothing existing is read or rewritten, no foreign key
-- reaches another table, and the release before this one neither reads nor writes them, so this
-- rolls (`internal/dispatch/store/README.md`).
-- The identifier is the UTC moment this was written, as `migrationid` requires of every migration
-- past the numbered series, which closed at 0161.
-- replaces: 20261112024320_priority_nodes.up.sql sha256:3fbd4274849d409e719a8704c02f090e34b97629c631222eec0dd3ca339f90e3
-- replaces: 20261112024320_priority_nodes.up.sql sha256:9789290cd3c80d6539731fb5800eae5ce36888c38f750d6d867d89812d59c1a2

create table priority_nodes (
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

create table priority_tuples (
  seq bigserial primary key,
  from_kind text not null,
  from_id text not null,
  kind text not null,
  to_kind text not null,
  to_id text not null,
  at timestamptz not null,
  who jsonb not null,
  source_event bigint not null,
  asserted boolean not null default true
);

-- The read indexes, the store's own three. `priority_tuples_current` is the current relations out
-- of a node, whose column order is the one that read's `distinct on` walks. `priority_tuples_values`
-- is the current value of an attribute. `priority_tuples_inbound` is `priority_tuples_current` with
-- the ends swapped, and is what answers "every issue that advances this priority".
create index priority_tuples_current on priority_tuples (from_kind, from_id, kind, to_kind, to_id, seq desc)
  where to_kind <> 'value';
create index priority_tuples_values on priority_tuples (from_kind, from_id, kind, seq desc)
  where to_kind = 'value';
create index priority_tuples_inbound on priority_tuples (to_kind, to_id, kind, from_kind, from_id, seq desc)
  where to_kind <> 'value';
