-- 20261206174111_graph_edges_reference_windows.up.sql
--
-- graph_edges restated with a document block's links answered by an arm of their own, driven by
-- block_refs, so a reader's source_seq window is applied before the arm probes the store for a link.
--
-- Its base is 20261206134540's definition: 20261126050007's, the restatement that holds every
-- change made to the view since 20261109215947 - the tuple arm's class `store`, tested first and
-- consulting no projection row, the sub-select's filter of the kinds the arm renders, and the
-- `lens_block` arm after the tuple arm - with the tuple arm's block_refs probe answering a
-- document block's link its block_refs row's source_seq. This migration's one change is the arm
-- of a document block's links below; every other arm, the column list and the order of the arms
-- are that base's, and the new arm comes last.
--
-- 20261206134540 reads a document-block link's source_seq from its block_refs row, through a
-- lateral probe that the store's tuple arm runs after its graph_nodes join. A reader's window on
-- source_seq (refs.Edges' Since and Through, the v1 since= and v2 after= feeds) therefore filters
-- an edge only after a graph_nodes probe and a block_refs probe for every link of the node read,
-- and a poll whose horizon is above every stamp of the node runs both for every link however few
-- of them it answers.
--
-- Here the tuple arm no longer answers a document block's links. It keeps, before its
-- `distinct on`, the class `store` - a changed_by_run, has_kind, triggered_by, constrained_by or
-- prevented_by out of any node but a finding of a lens, and a part_of or authored_by out of an
-- interaction, a lens, a risk or a constraint - tested first and answered with no projection row,
-- as 20261126050007 answers it: a requirement block's constrained_by has no block_refs row, so
-- the new arm never answers it, and this one must. It keeps too a block's in_document (rendered
-- as its part_of), a comment's and an ask's anchored_to and owned_by, an ask's followed_by and an
-- ask's shaped, with every probe and test of 20261206134540 for those rows: the shaped row still
-- needs its block_refs row and still answers its tuple's legacy_source_seq. Its sub-select states
-- those twelve kinds as a list beside the test over each tuple's from_kind, from_id and kind, a
-- list that test implies, so a read keyed on one end of an edge can read the store's indexes for
-- those kinds alone: graph_tuples_as_of_in by (to_kind, to_id, kind) for a node's inbound tuples,
-- and graph_tuples_current for a node's outbound ones, whose predicate
-- (`kind <> 'delivered_to'`) the list implies. The `lens_block` arm follows it as 20261126050007
-- wrote it.
--
-- The new last arm answers every other relation a block states, the rows the tuple arm answered
-- with 20261206134540's block_refs probe, from the block_refs rows that name a block's node. No
-- block_refs row projects a kind of the class `store` (refs' held_document_blocks.go), so this arm
-- and the tuple arm answer no relation twice:
--
--   - It keeps one row of each (node_address, kind, to_kind, to_id), the greatest source_seq,
--     nulls last, then the least artifact_id. Two rows of one edge come from two documents that
--     hold one node address. The greatest stamp only moves an edge's stamp forward as a later row
--     is written, so a feed's cursor never passes an edge its reader was not shown; a null stamp,
--     which fails every window, never hides a stamped row; and rows of one stamp give one output,
--     so artifact_id only makes the choice the same every time.
--   - PostgreSQL pushes a reader's test of a `distinct on` key column (the target, the source,
--     the kind) into that scan, and keeps a test of source_seq, which is no key column, above the
--     `distinct on`. So the window filters the deduplicated rows and nothing below them, and a
--     window that holds one of two rows of an edge cannot answer that row's stamp.
--   - Each probe runs only for a row the window kept. The block's node must be live, as the
--     tuple arm's graph_nodes join required. A pointer must be listed by block_ref_listed over
--     its attribute's targets (block_pointer_targets), and a mention is listed without the
--     lookup. Both tests are subqueries, which the planner never pushes below the
--     `distinct on`; `offset 0` keeps each one a probe of the row, as the tuple arm's `exists`
--     probes are kept.
--   - The newest tuple of the relation is read by seq, as the tuple arm's `distinct on` read it,
--     and the edge stands only while that newest tuple asserts; created_at is that tuple's `at`.
--     A link of any kind but delivered_to reads it through graph_tuples_current, whose partial
--     predicate the probe states as literals: an equality on a parameter implies no literal, so
--     without them the index could not serve the probe. delivered_to is a name a typed block's
--     block[] attribute may take, and graph_tuples_current leaves that kind out, so such a link
--     reads its newest tuple through graph_tuples_as_of_out (from_kind, from_id, kind, at desc,
--     seq desc): the block's own delivered_to tuples, which that index keeps in order of at and
--     not of seq, sorted by seq. Each of the two probes is gated on the link's kind, a test of the
--     outer row alone that the executor makes before it reads an index, so it reads one of the two.
--
-- The view keeps its seven columns and their types, and every other arm is 20261206134540's, the
-- `lens_block` arm among them. A row is answered as 20261206134540 answers it, but a block's link
-- that two block_refs rows carry, which 20261206134540 stamped with either row's source_seq. The
-- tuples keep their causes: nothing here writes a tuple. Re-stating the view holds graph_edges
-- ACCESS EXCLUSIVE for the migration's short transaction, so a reference read waits behind it; it
-- reads, refuses and rewrites no stored row, and creates no index, table or function.
-- kept for one release: asks-arms
set local lock_timeout = '5s';
set local statement_timeout = '1min';

create or replace view graph_edges (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq) as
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
  from asks k join artifacts a on a.id = coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid)
  where k.node_kind is null
  union all
  select 'comment', c.id::text, 'anchored_to', 'artifact', a.ref_key, c.created_at, null
  from comments c join artifacts a on a.id = (c.anchor->>'artifact_id')::uuid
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
  from comments c where c.replies_to_block is not null and c.replies_to_block not like 'ask/%'
  union all
  select 'comment', c.id::text, 'replies_to', 'ask_block', c.replies_to_block, c.created_at, null
  from comments c where c.replies_to_block is not null and c.replies_to_block like 'ask/%'
  union all
  select 'message', m.id::text, 'replies_to', 'message_block', m.replies_to_block, m.created_at, null
  from messages m where m.replies_to_block is not null
  union all
  -- The store's own arm, but a document block's links. Its sub-select keeps only the kinds the arm
  -- renders before the `distinct on` sorts the tuples, the class `store` first; both tests are over
  -- columns of the `distinct on` key, so they keep or drop whole relations and change no newest
  -- tuple. The class `store` consults no projection row, and the shaped row is an ask's, so its
  -- block_refs probe is the one pointer this arm still tests.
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
             when tuple.from_kind = 'comment' and tuple.kind in ('anchored_to', 'owned_by') then 'comment'
             when tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by') then 'ask'
             when tuple.from_kind = 'ask' and tuple.kind = 'followed_by' then 'ask_follower'
             when tuple.from_kind = 'ask' and tuple.kind = 'shaped' then 'block_ref'
           end as projects
    from graph_tuples tuple
    where tuple.to_kind <> 'value'
      and tuple.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by', 'part_of',
                         'authored_by', 'in_document', 'anchored_to', 'owned_by', 'followed_by', 'shaped')
      and ((not (tuple.from_kind = 'block' and tuple.from_id like 'lens/%')
            and (tuple.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by')
                 or (tuple.kind in ('part_of', 'authored_by')
                     and tuple.from_kind in ('interaction', 'lens', 'risk', 'constraint'))))
           or (tuple.from_kind = 'block' and tuple.kind = 'in_document')
           or (tuple.from_kind = 'comment' and tuple.kind in ('anchored_to', 'owned_by'))
           or (tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by'))
           or (tuple.from_kind = 'ask' and tuple.kind = 'followed_by')
           or (tuple.from_kind = 'ask' and tuple.kind = 'shaped'))
    order by tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id, tuple.seq desc
  ) edge
  join graph_nodes node on node.kind = edge.from_kind and node.id = edge.from_id
  where edge.asserted and node.state <> 'gone'
    and (edge.projects <> 'block_ref'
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
        end
  union all
  select 'lens_block', finding.from_id, finding.kind, finding.to_kind, finding.to_id, finding.created_at, finding.source_seq
  from (
    select distinct on (tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id)
           tuple.from_kind,
           tuple.from_id,
           tuple.kind,
           tuple.to_kind,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.asserted
    from graph_tuples tuple
    where tuple.from_kind = 'block' and tuple.from_id like 'lens/%'
      and tuple.kind in ('part_of', 'authored_by', 'changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by')
      and tuple.to_kind <> 'value'
    order by tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id, tuple.seq desc
  ) finding
  join graph_nodes node on node.kind = finding.from_kind and node.id = finding.from_id
  where finding.asserted and node.state <> 'gone'
  union all
  -- A document block's links: one block_refs row of each edge, windowed before the probes of the
  -- store, which run once for each row the window keeps.
  select 'block', link.node_address, link.kind, link.to_kind, link.to_id,
         coalesce(current_tuple.at, delivered_tuple.at), link.source_seq
  from (
    select distinct on (projected.node_address, projected.kind, projected.to_kind, projected.to_id)
           projected.node_address,
           projected.kind,
           projected.to_kind,
           projected.to_id,
           projected.source_seq
    from block_refs projected
    where projected.node_kind = 'block'
      and projected.to_kind <> 'value'
      and projected.kind not in ('part_of', 'in_document')
    order by projected.node_address, projected.kind, projected.to_kind, projected.to_id,
             projected.source_seq desc nulls last, projected.artifact_id
  ) link
  left join lateral (
    select tuple.at, tuple.asserted
    from graph_tuples tuple
    where link.kind <> 'delivered_to'
      and tuple.from_kind = 'block' and tuple.from_id = link.node_address and tuple.kind = link.kind
      and tuple.to_kind = link.to_kind and tuple.to_id = link.to_id
      and tuple.to_kind <> 'value' and tuple.kind <> 'delivered_to'
    order by tuple.seq desc
    limit 1
  ) current_tuple on true
  left join lateral (
    select tuple.at, tuple.asserted
    from graph_tuples tuple
    where link.kind = 'delivered_to'
      and tuple.from_kind = 'block' and tuple.from_id = link.node_address and tuple.kind = 'delivered_to'
      and tuple.to_kind = link.to_kind and tuple.to_id = link.to_id
    order by tuple.seq desc
    limit 1
  ) delivered_tuple on true
  where coalesce(current_tuple.asserted, delivered_tuple.asserted)
    and exists (
      select 1 from graph_nodes node
      where node.kind = 'block' and node.id = link.node_address and node.state <> 'gone'
      offset 0)
    and (link.kind = 'mentions'
         or (select block_ref_listed(block_pointer_targets(link.node_address, link.kind), link.to_id) offset 0));
