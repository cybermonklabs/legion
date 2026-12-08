-- 20261207104631_graph_edge_links_store_class_under_row_security.up.sql — graph_edge_links with main's store class in this release's leakproof form (INFRA-6168).
--
-- A database runs each version once, in version order. main's 20261126050002 and 20261126050007
-- gave graph_edges' tuple arm the class `store` (the relations the store holds with no projection
-- row behind them: changed_by_run, has_kind, triggered_by, constrained_by, prevented_by, and a
-- part_of or authored_by out of an interaction, a lens, a risk or a constraint). This release's
-- 20261129152640_graph_edges_leakproof_arms sorts after both and makes graph_edge_links from
-- 20261125163554's arm list, which holds neither change; so on every database it left the view
-- without it. This version comes after all three and states graph_edge_links once more, so every
-- database ends on this definition:
--
--   - graph_edge_links keeps its six arms, the arms of graph_edges whose edge kind is a column
--     (refs, the four tables of block links and the store's tuples), each word for word the arm of
--     graph_edges over the same table, so its tuple arm takes the class `store` too. The lens_block
--     arm stays out of it: a read keyed at an end of a typed kind (refs.edgesAt, which unions
--     graph_edge_links with the typed arms) reads an artifact's, an ask's, a comment's, a message's
--     or a component's edges, and no lens_block edge ends at any of them - a finding is part_of
--     its lens, authored_by its author, changed_by_run an interaction and constrained_by a
--     constraint - while a read keyed at a finding's own end reads graph_edges itself. api's
--     TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole/
--     graph_edge_links_are_graph_edges_own_arms holds the two views' texts to that.
--
-- graph_edges takes the same change, and dispatch_node_visible its arm for main's reasoning kinds,
-- in the next version, 20261207104632_graph_edges_store_class_under_row_security. The view has a
-- migration of its own because each of these migrations takes at most one lock of SHARE or
-- stronger (plan v140, rd-merge condition 10): a migration that restated both views held
-- graph_edge_links' ACCESS EXCLUSIVE while it waited for graph_edges', so it holds no relation
-- while it waits for another.
--
-- CREATE OR REPLACE VIEW replaces a view's options with the ones it states, so it states
-- security_invoker = on again. Re-stating the view takes ACCESS EXCLUSIVE on graph_edge_links for
-- the migration's short transaction, bounded by the runner's lock_timeout and tried again as every
-- lock wait is, so a reference read waits behind it, and it locks none of its base tables beyond a
-- read's lock. Nothing here reads, refuses or rewrites a row, and the census answers 0. Rollback is
-- an image rollback: the release before this one does not read graph_edge_links.
--
-- It names no role, so it comes before 20261207104634_dispatch_app_role.

create or replace view graph_edge_links (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq)
with (security_invoker = on) as
  select from_kind, from_id, kind, to_kind, to_id, created_at, source_seq from refs
  union all
  select 'block', from_node, kind, to_kind, to_id, created_at, source_seq
  from block_refs
  where (to_types is null or block_ref_listed(to_types, to_id))
    and node_kind is null
  union all
  select 'comment_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from comment_block_refs r
  join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id
  where b.position is not null
  union all
  select 'message_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from message_block_refs r
  join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id
  where b.position is not null
  union all
  select 'ask_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from ask_block_refs r
  join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
  where b.position is not null
  union all
  -- The store's own arm, as graph_edges states it.
  select edge.from_kind, edge.from_id, edge.kind, edge.to_kind, edge.to_id, edge.created_at, edge.source_seq
  from (
    select distinct on (tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id)
           tuple.from_kind,
           tuple.from_id,
           case when tuple.kind = 'in_document' then 'part_of' else tuple.kind end as kind,
           tuple.to_kind,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.kind as stated,
           tuple.asserted,
           case
             when not (tuple.from_kind = 'block' and tuple.from_id like 'lens/%')
               and (tuple.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by')
                    or (tuple.kind in ('part_of', 'authored_by')
                        and tuple.from_kind in ('interaction', 'lens', 'risk', 'constraint'))) then 'store'
             when tuple.from_kind = 'block' and tuple.kind = 'in_document' then 'block'
             when tuple.from_kind = 'block' and tuple.kind <> 'part_of' then 'block_ref'
             when tuple.from_kind = 'comment' and tuple.kind in ('anchored_to', 'owned_by') then 'comment'
             when tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by') then 'ask'
             when tuple.from_kind = 'ask' and tuple.kind = 'followed_by' then 'ask_follower'
             when tuple.from_kind = 'ask' and tuple.kind = 'shaped' then 'block_ref'
           end as projects
    from graph_tuples tuple
    where tuple.to_kind <> 'value'
      and ((not (tuple.from_kind = 'block' and tuple.from_id like 'lens/%')
            and (tuple.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by')
                 or (tuple.kind in ('part_of', 'authored_by')
                     and tuple.from_kind in ('interaction', 'lens', 'risk', 'constraint'))))
           or (tuple.from_kind = 'block' and tuple.kind = 'in_document')
           or (tuple.from_kind = 'block' and tuple.kind <> 'part_of')
           or (tuple.from_kind = 'comment' and tuple.kind in ('anchored_to', 'owned_by'))
           or (tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by'))
           or (tuple.from_kind = 'ask' and tuple.kind = 'followed_by')
           or (tuple.from_kind = 'ask' and tuple.kind = 'shaped'))
    order by tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id, tuple.seq desc
  ) edge
  join graph_nodes node on node.kind = edge.from_kind and node.id = edge.from_id
  where edge.asserted and node.state <> 'gone'
    and (edge.projects <> 'block_ref' or edge.stated = 'mentions'
         or block_ref_listed(block_pointer_targets(edge.from_id, edge.stated), edge.to_id))
    and case edge.projects
          when 'store' then true
          when 'block' then exists (
            select 1 from document_blocks projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'block_ref' then exists (
            select 1 from block_refs projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
              and projected.kind = edge.stated and projected.to_kind = edge.to_kind
              and projected.to_id = edge.to_id
            offset 0)
          when 'comment' then exists (
            select 1 from comments projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'ask' then exists (
            select 1 from asks projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'ask_follower' then exists (
            select 1 from ask_followers projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
              and projected.session_id = edge.to_id
            offset 0)
        end;
