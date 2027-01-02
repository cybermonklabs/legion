-- 20270101000100_items_follow_graph.up.sql - each write of a comment, of a question, of what the graph says
-- of one or of the id or the address of a document starts the fill and the guard of 20270101000050.
--
-- created_at has a default, which stands before the fill. So a statement that leaves the time to the
-- fill names created_at and gives null.
--
-- A save of a document writes the quote and orphaned of its anchors again, so a trigger names the document
-- of an anchor and not the anchor.
--
-- A change of project_key, owner or parties alone starts no guard. Their fills write the nodes and the facts
-- of many items in one transaction, in no order of the items, so two of them that took the locks on the
-- ids could wait for each other.
--
-- TRUNCATE runs no trigger of a row, so it would leave rows that differ from the graph. The two tables of
-- the graph refuse it, also in a session whose session_replication_role is replica. The tables that
-- repeat the graph need no such trigger: without a row nothing differs.
--
-- A trigger takes no lock that stops a read. The locks are taken together and never waited for,
-- because every save writes artifacts and the two tables of the graph.
lock table public.artifacts, public.asks, public.comments, public.graph_nodes, public.graph_tuples
  in share row exclusive mode nowait;

create trigger item_fill before insert on public.comments
  for each row when (new.author is null or new.created_at is null)
  execute function public.comments_fill();
create constraint trigger item_guard_insert after insert on public.comments
  deferrable initially immediate for each row
  execute function public.comments_guard();
create constraint trigger item_guard_update after update on public.comments
  deferrable initially deferred for each row
  when ((old.id, old.node_kind, old.node_address, old.author, old.created_at, old.artifact_id, old.anchor ->> 'artifact_id')
    is distinct from (new.id, new.node_kind, new.node_address, new.author, new.created_at, new.artifact_id, new.anchor ->> 'artifact_id'))
  execute function public.comments_guard();

create trigger item_fill before insert on public.asks
  for each row when (new.author is null or new.created_at is null)
  execute function public.asks_fill();
create constraint trigger item_guard_insert after insert on public.asks
  deferrable initially deferred for each row
  execute function public.asks_guard();
create constraint trigger item_guard_update after update on public.asks
  deferrable initially deferred for each row
  when ((old.id, old.node_kind, old.node_address, old.author, old.created_at, old.artifact_id, old.block_artifact_id, old.anchor ->> 'artifact_id')
    is distinct from (new.id, new.node_kind, new.node_address, new.author, new.created_at, new.artifact_id, new.block_artifact_id, new.anchor ->> 'artifact_id'))
  execute function public.asks_guard();

create constraint trigger item_guard_update after update on public.graph_nodes
  deferrable initially deferred for each row
  when (old.kind in ('ask', 'comment')
    and (old.kind, old.id, old.made_by, old.made_at) is distinct from (new.kind, new.id, new.made_by, new.made_at))
  execute function public.graph_nodes_item_guard();
create constraint trigger item_guard_delete after delete on public.graph_nodes
  deferrable initially deferred for each row
  when (old.kind in ('ask', 'comment'))
  execute function public.graph_nodes_item_guard();

create constraint trigger item_guard_insert after insert on public.graph_tuples
  deferrable initially deferred for each row
  when (new.from_kind in ('ask', 'comment') and new.to_kind = 'artifact'
    and new.kind in ('anchored_to', 'owned_by', 'part_of'))
  execute function public.graph_tuples_item_guard();
create constraint trigger item_guard_update after update on public.graph_tuples
  deferrable initially deferred for each row
  when (((old.from_kind in ('ask', 'comment') and old.to_kind = 'artifact' and old.kind in ('anchored_to', 'owned_by', 'part_of'))
      or (new.from_kind in ('ask', 'comment') and new.to_kind = 'artifact' and new.kind in ('anchored_to', 'owned_by', 'part_of')))
    and (old.from_kind, old.from_id, old.kind, old.to_kind, old.to_id, old.asserted, old.seq)
      is distinct from (new.from_kind, new.from_id, new.kind, new.to_kind, new.to_id, new.asserted, new.seq))
  execute function public.graph_tuples_item_guard();
create constraint trigger item_guard_delete after delete on public.graph_tuples
  deferrable initially deferred for each row
  when (old.from_kind in ('ask', 'comment') and old.to_kind = 'artifact'
    and old.kind in ('anchored_to', 'owned_by', 'part_of'))
  execute function public.graph_tuples_item_guard();

create constraint trigger item_guard_update after update on public.artifacts
  deferrable initially deferred for each row
  when ((old.id, old.ref_key) is distinct from (new.id, new.ref_key))
  execute function public.artifacts_item_guard();
create constraint trigger item_guard_delete after delete on public.artifacts
  deferrable initially deferred for each row
  execute function public.artifacts_item_guard();

create trigger item_guard_truncate before truncate on public.graph_nodes
  for each statement execute function public.graph_truncate_refused();
alter table public.graph_nodes enable always trigger item_guard_truncate;
create trigger item_guard_truncate before truncate on public.graph_tuples
  for each statement execute function public.graph_truncate_refused();
alter table public.graph_tuples enable always trigger item_guard_truncate;
