-- graph_edges becomes a list of small views, its parts, so that two changes of two parts do not write one text.
-- Beside this directory, graph_edges.sql holds the list and graph_edges/<part>.sql each part, and
-- TestGraphEdgesReadsWhatItsFilesState compares them with the database.
--
-- Every arm, filter and column is as 20261231202300_graph_edges_block_membership.up.sql states it. A view on its own
-- makes an untyped null a text, so each null names its type.
--
-- It reads and changes no stored row, and the release before reads the same edges from graph_edges, so a rollback is
-- an image rollback. The last statement waits for the open reads of graph_edges, and later reads wait behind it, so a
-- try gives up after three seconds and the runner tries again.
set local lock_timeout = '3s';

create or replace view graph_edges_refs
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, null::text
  from refs;

create or replace view graph_edges_block_refs
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'block', from_node, kind, to_kind, to_id, created_at, source_seq, null::text
  from block_refs
  where (to_types is null or block_ref_listed(to_types, to_id))
    and node_kind is null;

create or replace view graph_edges_comment_block_refs
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'comment_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq, null::text
  from comment_block_refs r
  join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id
  where b.position is not null;

create or replace view graph_edges_message_block_refs
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'message_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq, null::text
  from message_block_refs r
  join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id
  where b.position is not null;

create or replace view graph_edges_ask_block_refs
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'ask_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq, null::text
  from ask_block_refs r
  join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
  where b.position is not null;

create or replace view graph_edges_parents
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'issue', key, 'child_of', 'issue', parent_key, created_at, null::bigint, null::text
  from issues where parent_key is not null
  union all
  select 'artifact', id::text, 'attached_to', 'issue', issue_key, created_at, null::bigint, null::text
  from artifacts where issue_key is not null;

create or replace view graph_edges_issue_links
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'issue', issue_key, 'blocked_by', 'issue', target_key, created_at, null::bigint, null::text
  from issue_links where kind = 'blocked_by';

create or replace view graph_edges_issue_components
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'issue', m.issue_key, 'affects', 'component', m.project_key || '/' || m.component_id, c.updated_at, null::bigint, null::text
  from issue_component_members m join issue_components c using (issue_key);

create or replace view graph_edges_components
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'component', c.project_key || '/' || c.id, 'part_of', 'component', c.project_key || '/' || c.parent, s.imported_at, null::bigint, null::text
  from components c join architecture_snapshots s on s.id = c.snapshot_id
  where c.parent is not null
  union all
  select 'component', d.project_key || '/' || d.from_id, 'depends_on', 'component', d.project_key || '/' || d.to_id, s.imported_at, null::bigint, d.kind
  from component_depends d
  join components c on c.project_key = d.project_key and c.id = d.from_id
  join architecture_snapshots s on s.id = c.snapshot_id;

-- kept for one release: asks-arms
create or replace view graph_edges_asks
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'ask', k.id::text, 'anchored_to', 'artifact', a.ref_key, k.created_at, null::bigint, null::text
  from asks k join artifacts a on a.id = coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid)
  where k.node_kind is null
  union all
  select 'ask', k.id::text, 'owned_by', 'artifact', a.ref_key, k.created_at, null::bigint, null::text
  from asks k join artifacts a on a.id = k.artifact_id
  where k.node_kind is null
  union all
  select 'ask', ask_id::text, 'followed_by', 'session', session_id, since, null::bigint, null::text
  from ask_followers
  where node_kind is null;

create or replace view graph_edges_comments
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'comment', c.id::text, 'anchored_to', 'artifact', a.ref_key, c.created_at, null::bigint, null::text
  from comments c join artifacts a on a.id = (c.anchor->>'artifact_id')::uuid
  where c.node_kind is null
  union all
  select 'comment', c.id::text, 'owned_by', 'artifact', a.ref_key, c.created_at, null::bigint, null::text
  from comments c join artifacts a on a.id = c.artifact_id
  where c.node_kind is null
  union all
  select 'comment', id::text, 'replies_to', 'comment', reply_to::text, created_at, null::bigint, null::text
  from comments where reply_to is not null
  union all
  select 'comment', id::text, 'answers', 'comment', answers::text, created_at, null::bigint, null::text
  from comments where answers is not null
  union all
  select 'comment', id::text, 'replies_to', 'ask', ask_id::text, created_at, null::bigint, null::text
  from comments where ask_id is not null
  union all
  select 'comment', c.id::text, 'replies_to', 'comment_block', c.replies_to_block, c.created_at, null::bigint, null::text
  from comments c where c.replies_to_block is not null and c.replies_to_block not like 'ask/%'
  union all
  select 'comment', c.id::text, 'replies_to', 'ask_block', c.replies_to_block, c.created_at, null::bigint, null::text
  from comments c where c.replies_to_block is not null and c.replies_to_block like 'ask/%';

create or replace view graph_edges_messages
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'message', id::text, 'replies_to', 'message', in_reply_to::text, created_at, null::bigint, null::text
  from messages where in_reply_to is not null
  union all
  select 'message', m.id::text, 'replies_to', 'message_block', m.replies_to_block, m.created_at, null::bigint, null::text
  from messages m where m.replies_to_block is not null;

create or replace view graph_edges_blocks
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'block', d.node_id, 'part_of', 'artifact', a.ref_key, d.created_at, null::bigint, null::text
  from document_blocks d join artifacts a on a.id = d.artifact_id
  where d.node_kind is null
  union all
  -- `offset 0` keeps the test a probe of the node's primary key for each row, whatever the statistics say.
  select 'block', d.node_address, 'part_of', 'artifact', a.ref_key, d.created_at, null::bigint, null::text
  from document_blocks d join artifacts a on a.id = d.artifact_id
  where d.node_kind = 'block' and exists (
    select 1 from graph_nodes node
    where node.kind = d.node_kind and node.id = d.node_address and node.state <> 'gone'
    offset 0)
  union all
  select 'comment_block', b.node_id, 'part_of', 'comment', b.comment_id::text, b.created_at, null::bigint, null::text
  from comment_blocks b where b.position is not null
  union all
  select 'message_block', b.node_id, 'part_of', 'message', b.message_id::text, b.created_at, null::bigint, null::text
  from message_blocks b where b.position is not null
  union all
  select 'ask_block', b.node_id, 'part_of', 'ask', b.ask_id::text, b.created_at, null::bigint, null::text
  from ask_blocks b where b.position is not null;

-- kept for one release: asks-arms
create or replace view graph_edges_tuples
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  -- The store's own arm. Its sub-select keeps only the kinds the arm renders, the test that
  -- `projects` is not null spelled over the tuple's own from_kind, from_id and kind, before the
  -- `distinct on` sorts the tuples: all three are columns of the `distinct on` key, so the test
  -- keeps or drops whole groups and changes no row the arm answers, and a read keyed on one end of
  -- an edge sorts only that node's tuples of those kinds.
  select edge.from_kind, edge.from_id, edge.kind, edge.to_kind, edge.to_id, edge.created_at, edge.source_seq, null::text
  from (
    select distinct on (tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id)
           tuple.from_kind,
           tuple.from_id,
           tuple.kind,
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
             when tuple.from_kind = 'block' and tuple.kind <> 'part_of' and tuple.kind <> 'in_document' then 'block_ref'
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
           or (tuple.from_kind = 'block' and tuple.kind <> 'part_of' and tuple.kind <> 'in_document')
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
          -- By the tuple's source alone, with the kind and the target tested on the rows read
          -- (refs' TestTheInboundEdgeReadProbesBlockRefsByEachTuplesSource holds its plan).
          when 'block_ref' then exists (
            select 1 from (
              select projected.kind, projected.to_kind, projected.to_id from block_refs projected
              where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
              offset 0) projected
            where projected.kind = edge.stated and projected.to_kind = edge.to_kind
              and projected.to_id = edge.to_id)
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
  select 'lens_block', finding.from_id, finding.kind, finding.to_kind, finding.to_id, finding.created_at, finding.source_seq, null::text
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
  where finding.asserted and node.state <> 'gone';

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) on graph_edges_refs to dispatch_reader;
    grant select (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) on graph_edges_block_refs to dispatch_reader;
    grant select (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) on graph_edges_comment_block_refs to dispatch_reader;
    grant select (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) on graph_edges_message_block_refs to dispatch_reader;
    grant select (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) on graph_edges_ask_block_refs to dispatch_reader;
    grant select (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) on graph_edges_parents to dispatch_reader;
    grant select (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) on graph_edges_issue_links to dispatch_reader;
    grant select (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) on graph_edges_issue_components to dispatch_reader;
    grant select (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) on graph_edges_components to dispatch_reader;
    grant select (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) on graph_edges_asks to dispatch_reader;
    grant select (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) on graph_edges_comments to dispatch_reader;
    grant select (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) on graph_edges_messages to dispatch_reader;
    grant select (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) on graph_edges_blocks to dispatch_reader;
    grant select (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) on graph_edges_tuples to dispatch_reader;
  end if;
end
$$;

create or replace view graph_edges
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select * from graph_edges_refs
  union all
  select * from graph_edges_block_refs
  union all
  select * from graph_edges_comment_block_refs
  union all
  select * from graph_edges_message_block_refs
  union all
  select * from graph_edges_ask_block_refs
  union all
  select * from graph_edges_parents
  union all
  select * from graph_edges_issue_links
  union all
  select * from graph_edges_issue_components
  union all
  select * from graph_edges_components
  union all
  select * from graph_edges_asks
  union all
  select * from graph_edges_comments
  union all
  select * from graph_edges_messages
  union all
  select * from graph_edges_blocks
  union all
  select * from graph_edges_tuples;
