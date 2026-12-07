-- 20261129152640_graph_edges_leakproof_arms.up.sql — graph_edges' keyed reads keep their indexes under
-- row security (plan D6, group C and F, INFRA-6168).
--
-- Under row security PostgreSQL uses no index for a condition that calls a function that is not
-- leakproof on a table with a policy. A read keyed on one end of an edge (refs.Edges, refs.Outgoing)
-- filters graph_edges by that end, and the filter reaches each arm as a condition on the arm's own
-- expression: on an arm whose end is an item's uuid, `reply_to::text = $1`, which calls uuid_out on
-- comments' column; on a component's, `project_key || '/' || id = $1`, which calls textcat. Neither
-- is leakproof, so dispatch_app reads comments, messages, asks, ask_followers, the item blocks
-- tables and the component tables whole for every such read, where the owner read the *_id_text and
-- *_node expression indexes.
--
-- The view's columns are text, and their order and types are what every reader binds, so no arm can
-- give the filter a typed column to compare. The keyed reads take form F1 instead: they read each arm
-- whose keyed end is an item's uuid or a component's address from its table, comparing the table's
-- own typed columns with the key (`c.reply_to = <the key as a canonical uuid>`, `project_key` and
-- `id` one by one), which the primary keys and typed indexes serve (refs/graph.go, typedEdgeArms).
-- They read every other edge at that end from graph_edge_links, made here: the arms of graph_edges
-- whose edge kind is a column - refs, the four tables of block links and the store's own tuples -
-- whose two ends are text columns of their own tables, which a text filter reaches as a leakproof
-- texteq. graph_edge_links' six arms are graph_edges' six arms of the same tables, word for word:
-- api's TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole/
-- graph_edge_links_are_graph_edges_own_arms holds the two views' texts to that, so an arm changed
-- in one view and not the other fails it.
--
-- A component's children, the components that depend on it and the issues it affects are found by
-- the component's project and id compared one by one, and no index keys those columns the way the
-- three *_node expression indexes key the joined address. The three typed indexes those reads take
-- - components (project_key, parent), component_depends (project_key, to_id) and
-- issue_component_members (project_key, component_id) - are built concurrently, each in a migration
-- of its own after this one (20261129162727, 20261129162728, 20261129162729), so no build holds
-- SHARE on a component table against the writes of the build before this one while both run.
--
-- graph_edges is stated again with every arm of 20261125163554 in the same order (including its
-- ask changes: the asks arms of anchored_to and owned_by and the ask_followers arm of followed_by
-- answer only rows whose node_kind is null, and the tuple arm's projects case holds the three ask
-- arms with their exists probes), and two changes.
-- The two arms over comments.replies_to_block tell an ask's part from a comment's block by
-- starts_with(replies_to_block, 'ask/'), which is leakproof, where they read `like 'ask/%'`, which is
-- not. The two answer the same rows: `/` is no pattern character, and both arms test that the column
-- is not null. And the two anchored_to arms, which join an ask or a comment to the document its
-- anchor names on an expression of the anchor (asks_anchor_artifact, comments_anchor_artifact), read
-- through dispatch_document_anchored_asks and dispatch_document_anchored_comments, made here: a read
-- keyed at a document's end (refs.Edges into a document, refs.ReferencedBy) reads the document by its
-- ref_key under row security and the function finds the asks and comments anchored to it, by that
-- document's id alone, through the expression index, which under row security no join condition
-- keeps (form F2, plan D6 group E); each ask and comment it answers is read by its id under row
-- security, so the arm answers the rows it answered. A read keyed at the item's end reads the item
-- by its id and its document by artifacts_pkey: the arm computes the anchor's document id behind
-- `offset 0` (form F1), so the join compares two uuid columns, which no row security keeps from the
-- key, and the function then answers that document's items, the item among them. The two
-- FROM-less lateral selects write `limit all offset 0` because sqruff 0.44.0 cannot parse an OFFSET
-- without a FROM; the fence is the `offset 0`. Each arm still reads its own table first, so the arm
-- is named by it. CREATE OR REPLACE VIEW replaces a view's options with the ones it states, so it
-- states security_invoker = on again (20261128165639), and graph_edge_links is made with it:
-- each reads its base tables under the row security of whoever reads it. The role migration's
-- default privileges give dispatch_app select on the new view, as on every relation this login
-- creates.
--
-- Re-stating graph_edges holds it ACCESS EXCLUSIVE for the migration's short transaction, so a
-- reference read waits behind it; creating graph_edge_links locks none of its base tables beyond
-- ACCESS SHARE. Nothing here refuses or rewrites a row. Rollback is an image rollback: the release
-- before this one reads graph_edges alone, which answers what it answered, and calls neither
-- function. store.TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds how each
-- function runs.

create view graph_edge_links (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq)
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
             when tuple.from_kind = 'block' and tuple.kind = 'in_document' then 'block'
             when tuple.from_kind = 'block' and tuple.kind <> 'part_of' then 'block_ref'
             when tuple.from_kind = 'comment' and tuple.kind in ('anchored_to', 'owned_by') then 'comment'
             when tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by') then 'ask'
             when tuple.from_kind = 'ask' and tuple.kind = 'followed_by' then 'ask_follower'
             when tuple.from_kind = 'ask' and tuple.kind = 'shaped' then 'block_ref'
           end as projects
    from graph_tuples tuple
    where tuple.to_kind <> 'value'
      and ((tuple.from_kind = 'block' and tuple.kind = 'in_document')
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

-- The asks anchored to the document whose id is artifact: an ask block's document
-- (block_artifact_id), else the document its anchor names, as asks_anchor_artifact keys them and
-- graph_edges' anchored_to arm joins them.
create function public.dispatch_document_anchored_asks(artifact uuid)
returns table (id uuid)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
as $$
	select k.id from public.asks k
	where coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid) = $1
$$;

-- The comments anchored to the document whose id is artifact, as comments_anchor_artifact keys them
-- and graph_edges' anchored_to arm joins them.
create function public.dispatch_document_anchored_comments(artifact uuid)
returns table (id uuid)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
as $$
	select c.id from public.comments c
	where (c.anchor->>'artifact_id')::uuid = $1
$$;

create or replace view graph_edges (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq)
with (security_invoker = on) as
  select from_kind, from_id, kind, to_kind, to_id, created_at, source_seq from refs
  union all
  select 'issue', key, 'child_of', 'issue', parent_key, created_at, null
  from issues where parent_key is not null
  union all
  select 'issue', issue_key, 'blocked_by', 'issue', target_key, created_at, null
  from issue_links where kind = 'blocked_by'
  union all
  select 'artifact', id::text, 'attached_to', 'issue', issue_key, created_at, null
  from artifacts where issue_key is not null
  union all
  select 'ask', k.id::text, 'anchored_to', 'artifact', a.ref_key, k.created_at, null
  from asks k
  cross join lateral (select coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid) as id limit all offset 0) anchored
  join (artifacts a cross join lateral public.dispatch_document_anchored_asks(a.id) found)
    on a.id = anchored.id and found.id = k.id
  where k.node_kind is null
  union all
  select 'comment', c.id::text, 'anchored_to', 'artifact', a.ref_key, c.created_at, null
  from comments c
  cross join lateral (select (c.anchor->>'artifact_id')::uuid as id limit all offset 0) anchored
  join (artifacts a cross join lateral public.dispatch_document_anchored_comments(a.id) found)
    on a.id = anchored.id and found.id = c.id
  where c.node_kind is null
  union all
  select 'ask', k.id::text, 'owned_by', 'artifact', a.ref_key, k.created_at, null
  from asks k join artifacts a on a.id = k.artifact_id
  where k.node_kind is null
  union all
  select 'comment', c.id::text, 'owned_by', 'artifact', a.ref_key, c.created_at, null
  from comments c join artifacts a on a.id = c.artifact_id
  where c.node_kind is null
  union all
  select 'comment', id::text, 'replies_to', 'comment', reply_to::text, created_at, null
  from comments where reply_to is not null
  union all
  select 'comment', id::text, 'answers', 'comment', answers::text, created_at, null
  from comments where answers is not null
  union all
  select 'comment', id::text, 'replies_to', 'ask', ask_id::text, created_at, null
  from comments where ask_id is not null
  union all
  select 'message', id::text, 'replies_to', 'message', in_reply_to::text, created_at, null
  from messages where in_reply_to is not null
  union all
  select 'ask', ask_id::text, 'followed_by', 'session', session_id, since, null
  from ask_followers
  where node_kind is null
  union all
  select 'component', c.project_key || '/' || c.id, 'part_of', 'component', c.project_key || '/' || c.parent, s.imported_at, null
  from components c join architecture_snapshots s on s.id = c.snapshot_id
  where c.parent is not null
  union all
  select 'component', d.project_key || '/' || d.from_id, 'depends_on', 'component', d.project_key || '/' || d.to_id, s.imported_at, null
  from component_depends d
  join components c on c.project_key = d.project_key and c.id = d.from_id
  join architecture_snapshots s on s.id = c.snapshot_id
  union all
  select 'issue', m.issue_key, 'affects', 'component', m.project_key || '/' || m.component_id, c.updated_at, null
  from issue_component_members m join issue_components c using (issue_key)
  union all
  select 'block', from_node, kind, to_kind, to_id, created_at, source_seq
  from block_refs
  where (to_types is null or block_ref_listed(to_types, to_id))
    and node_kind is null
  union all
  select 'block', d.node_id, 'part_of', 'artifact', a.ref_key, d.created_at, null
  from document_blocks d join artifacts a on a.id = d.artifact_id
  where d.node_kind is null
  union all
  select 'comment_block', b.node_id, 'part_of', 'comment', b.comment_id::text, b.created_at, null
  from comment_blocks b where b.position is not null
  union all
  select 'message_block', b.node_id, 'part_of', 'message', b.message_id::text, b.created_at, null
  from message_blocks b where b.position is not null
  union all
  select 'ask_block', b.node_id, 'part_of', 'ask', b.ask_id::text, b.created_at, null
  from ask_blocks b where b.position is not null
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
  select 'comment', c.id::text, 'replies_to', 'comment_block', c.replies_to_block, c.created_at, null
  from comments c where c.replies_to_block is not null and not starts_with(c.replies_to_block, 'ask/')
  union all
  select 'comment', c.id::text, 'replies_to', 'ask_block', c.replies_to_block, c.created_at, null
  from comments c where c.replies_to_block is not null and starts_with(c.replies_to_block, 'ask/')
  union all
  select 'message', m.id::text, 'replies_to', 'message_block', m.replies_to_block, m.created_at, null
  from messages m where m.replies_to_block is not null
  union all
  -- The store's own arm. Its sub-select keeps only the kinds the arm renders, the test that
  -- `projects` is not null spelled over the tuple's own from_kind and kind, before the
  -- `distinct on` sorts the tuples: both are columns of the `distinct on` key, so the test keeps or
  -- drops whole groups and changes no row the arm answers, and a read keyed on one end of an edge
  -- sorts only that node's tuples of those kinds.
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
             when tuple.from_kind = 'block' and tuple.kind = 'in_document' then 'block'
             when tuple.from_kind = 'block' and tuple.kind <> 'part_of' then 'block_ref'
             when tuple.from_kind = 'comment' and tuple.kind in ('anchored_to', 'owned_by') then 'comment'
             when tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by') then 'ask'
             when tuple.from_kind = 'ask' and tuple.kind = 'followed_by' then 'ask_follower'
             when tuple.from_kind = 'ask' and tuple.kind = 'shaped' then 'block_ref'
           end as projects
    from graph_tuples tuple
    where tuple.to_kind <> 'value'
      and ((tuple.from_kind = 'block' and tuple.kind = 'in_document')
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
