-- A reader from whom no project is hidden loses nothing to a missing endpoint, so an edge to something that does not
-- exist stays listed to them. Every login reads the view, and PostgreSQL checks EXECUTE on each function that its plan
-- names, so the view asks through a function that every login may call.
set local lock_timeout = '3s';
create function public.dispatch_viewer_graph_node_recorded(p_kind text, p_id text) returns boolean
language plpgsql stable parallel safe security invoker
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if current_user <> 'dispatch_app' then
    return false;
  end if;
  return public.dispatch_graph_node_recorded(p_kind, p_id);
end
$$;
grant execute on function public.dispatch_viewer_graph_node_recorded(text, text) to public;

create function public.dispatch_viewer_reads_every_project() returns boolean
language plpgsql stable parallel safe security invoker
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if current_user <> 'dispatch_app' then
    return false;
  end if;
  return public.dispatch_viewer_sees_every_project();
end
$$;
grant execute on function public.dispatch_viewer_reads_every_project() to public;

-- The caller's own row security decides each stored endpoint, so the view repeats no part of that rule and an edge that
-- ends at the shared catalogue stands wherever its endpoint does.
-- Computing lookup keys behind OFFSET 0 leaves only plain-column comparisons below each row-security barrier.
create or replace view public.graph_edges
		(from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
		with (security_invoker = true) as
		select g.* from (select from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, null from refs
  union all
  select 'issue', key, 'child_of', 'issue', parent_key, created_at, null, null
  from issues where parent_key is not null
  union all
  select 'issue', issue_key, 'blocked_by', 'issue', target_key, created_at, null, null
  from issue_links where kind = 'blocked_by'
  union all
  select 'artifact', id::text, 'attached_to', 'issue', issue_key, created_at, null, null
  from artifacts where issue_key is not null
  union all
  select 'ask', k.id::text, 'anchored_to', 'artifact', a.ref_key, k.created_at, null, null
  from asks k join artifacts a on a.id = coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid)
  where k.node_kind is null
  union all
  select 'comment', c.id::text, 'anchored_to', 'artifact', a.ref_key, c.created_at, null, null
  from comments c join artifacts a on a.id = (c.anchor->>'artifact_id')::uuid
  where c.node_kind is null
  union all
  select 'ask', k.id::text, 'owned_by', 'artifact', a.ref_key, k.created_at, null, null
  from asks k join artifacts a on a.id = k.artifact_id
  where k.node_kind is null
  union all
  select 'comment', c.id::text, 'owned_by', 'artifact', a.ref_key, c.created_at, null, null
  from comments c join artifacts a on a.id = c.artifact_id
  where c.node_kind is null
  union all
  select 'comment', id::text, 'replies_to', 'comment', reply_to::text, created_at, null, null
  from comments where reply_to is not null
  union all
  select 'comment', id::text, 'answers', 'comment', answers::text, created_at, null, null
  from comments where answers is not null
  union all
  select 'comment', id::text, 'replies_to', 'ask', ask_id::text, created_at, null, null
  from comments where ask_id is not null
  union all
  select 'message', id::text, 'replies_to', 'message', in_reply_to::text, created_at, null, null
  from messages where in_reply_to is not null
  union all
  select 'ask', ask_id::text, 'followed_by', 'session', session_id, since, null, null
  from ask_followers
  where node_kind is null
  union all
  select 'component', c.project_key || '/' || c.id, 'part_of', 'component', c.project_key || '/' || c.parent, s.imported_at, null, null
  from components c join architecture_snapshots s on s.id = c.snapshot_id
  where c.parent is not null
  union all
  select 'component', d.project_key || '/' || d.from_id, 'depends_on', 'component', d.project_key || '/' || d.to_id, s.imported_at, null, d.kind
  from component_depends d
  join components c on c.project_key = d.project_key and c.id = d.from_id
  join architecture_snapshots s on s.id = c.snapshot_id
  union all
  select 'issue', m.issue_key, 'affects', 'component', m.project_key || '/' || m.component_id, c.updated_at, null, null
  from issue_component_members m join issue_components c using (issue_key)
  union all
  select 'block', from_node, kind, to_kind, to_id, created_at, source_seq, null
  from block_refs
  where (to_types is null or block_ref_listed(to_types, to_id))
    and node_kind is null
  union all
  select 'block', d.node_id, 'part_of', 'artifact', a.ref_key, d.created_at, null, null
  from document_blocks d join artifacts a on a.id = d.artifact_id
  where d.node_kind is null
  union all
  select 'comment_block', b.node_id, 'part_of', 'comment', b.comment_id::text, b.created_at, null, null
  from comment_blocks b where b.position is not null
  union all
  select 'message_block', b.node_id, 'part_of', 'message', b.message_id::text, b.created_at, null, null
  from message_blocks b where b.position is not null
  union all
  select 'ask_block', b.node_id, 'part_of', 'ask', b.ask_id::text, b.created_at, null, null
  from ask_blocks b where b.position is not null
  union all
  select 'comment_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq, null
  from comment_block_refs r
  join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id
  where b.position is not null
  union all
  select 'message_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq, null
  from message_block_refs r
  join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id
  where b.position is not null
  union all
  select 'ask_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq, null
  from ask_block_refs r
  join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
  where b.position is not null
  union all
  select 'comment', c.id::text, 'replies_to', 'comment_block', c.replies_to_block, c.created_at, null, null
  from comments c where c.replies_to_block is not null and c.replies_to_block not like 'ask/%'
  union all
  select 'comment', c.id::text, 'replies_to', 'ask_block', c.replies_to_block, c.created_at, null, null
  from comments c where c.replies_to_block is not null and c.replies_to_block like 'ask/%'
  union all
  select 'message', m.id::text, 'replies_to', 'message_block', m.replies_to_block, m.created_at, null, null
  from messages m where m.replies_to_block is not null
  union all
  -- The store's own arm. Its sub-select keeps only the kinds the arm renders, the test that
  -- `projects` is not null spelled over the tuple's own from_kind, from_id and kind, before the
  -- `distinct on` sorts the tuples: all three are columns of the `distinct on` key, so the test
  -- keeps or drops whole groups and changes no row the arm answers, and a read keyed on one end of
  -- an edge sorts only that node's tuples of those kinds.
  select edge.from_kind, edge.from_id, edge.kind, edge.to_kind, edge.to_id, edge.created_at, edge.source_seq, null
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
          -- By the tuple's source alone, with the kind and the target tested on the rows read
          -- (20261218043224's header; refs' TestTheInboundEdgeReadProbesBlockRefsByEachTuplesSource
          -- holds its plan).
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
  select 'lens_block', finding.from_id, finding.kind, finding.to_kind, finding.to_id, finding.created_at, finding.source_seq, null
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
  where finding.asserted and node.state <> 'gone') g
where
  (current_user <> 'dispatch_app' or (select public.dispatch_viewer_reads_every_project())
    or case (case g.from_kind when 'lens_block' then 'block' else g.from_kind end)
    when 'issue' then exists (
      select 1 from (select g.from_id as key offset 0) source_key
      join issues source_row on source_row.key = source_key.key offset 0)
    when 'artifact' then (
      (g.kind = 'changed_by_run' and exists (
        select 1 from (select g.from_id as key offset 0) source_key
        join artifacts source_row on source_row.ref_key = source_key.key offset 0))
      or exists (
        select 1 from (
          select case when raw.address ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
            then raw.address::uuid end as key
          from (select g.from_id as address offset 0) raw offset 0
        ) source_key join artifacts source_row on source_row.id = source_key.key
        where source_row.ref_key is not null offset 0))
    when 'ask' then exists (
      select 1 from (
        select case when pg_input_is_valid(raw.address, 'uuid') then raw.address::uuid end as key
        from (select g.from_id as address offset 0) raw offset 0
      ) source_key join asks source_row on source_row.id = source_key.key offset 0)
    when 'comment' then exists (
      select 1 from (
        select case when pg_input_is_valid(raw.address, 'uuid') then raw.address::uuid end as key
        from (select g.from_id as address offset 0) raw offset 0
      ) source_key join comments source_row on source_row.id = source_key.key offset 0)
    when 'message' then exists (
      select 1 from (
        select case when pg_input_is_valid(raw.address, 'uuid') then raw.address::uuid end as key
        from (select g.from_id as address offset 0) raw offset 0
      ) source_key join messages source_row on source_row.id = source_key.key offset 0)
    when 'component' then exists (
      select 1 from (
        select split_part(raw.address, '/', 1) as project_key,
          case when strpos(raw.address, '/') > 0 then substr(raw.address, strpos(raw.address, '/') + 1) end as id
        from (select g.from_id as address offset 0) raw offset 0
      ) source_key join components source_row
        on source_row.project_key = source_key.project_key and source_row.id = source_key.id offset 0)
    when 'result' then exists (
      select 1 from (
        select case when pg_input_is_valid(raw.address, 'uuid') then raw.address::uuid end as key
        from (select g.from_id as address offset 0) raw offset 0
      ) source_key join check_results source_row on source_row.id = source_key.key offset 0)
    when 'project' then exists (
      select 1 from (select g.from_id as key offset 0) source_key
      join projects source_row on source_row.key = source_key.key offset 0)
    when 'handoff' then exists (
      select 1 from (
        select case when pg_input_is_valid(raw.address, 'uuid') then raw.address::uuid end as key
        from (select g.from_id as address offset 0) raw offset 0
      ) source_key join handoffs source_row on source_row.id = source_key.key offset 0)
    when 'block' then case when g.from_id like 'lens/%' then true else exists (
      select 1 from (select split_part(g.from_id, '#', 1) as key offset 0) source_key
      join artifacts source_parent on source_parent.ref_key = source_key.key offset 0) end
    when 'ask_block' then exists (
      select 1 from (select g.from_id as key offset 0) source_key
      join ask_blocks source_row on source_row.node_id = source_key.key
      join asks source_parent on source_parent.id = source_row.ask_id offset 0)
    when 'comment_block' then exists (
      select 1 from (select g.from_id as key offset 0) source_key
      join comment_blocks source_row on source_row.node_id = source_key.key
      join comments source_parent on source_parent.id = source_row.comment_id offset 0)
    when 'message_block' then exists (
      select 1 from (select g.from_id as key offset 0) source_key
      join message_blocks source_row on source_row.node_id = source_key.key
      join messages source_parent on source_parent.id = source_row.message_id offset 0)
    else true end)
  -- The role test stands before the lookup, or a server that works as the owner reads graph_nodes for every edge.
  and (current_user <> 'dispatch_app' or coalesce((select true from (
    select (case g.from_kind when 'lens_block' then 'block' else g.from_kind end) as kind,
      case g.from_kind when 'artifact' then coalesce(
        case when g.kind = 'changed_by_run' then (
          select edge_artifact.ref_key from (select g.from_id as key offset 0) edge_key
          join artifacts edge_artifact on edge_artifact.ref_key = edge_key.key) end,
        (select store_artifact.ref_key from (
          select case when raw.address ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
            then raw.address::uuid end as id
          from (select g.from_id as address offset 0) raw offset 0
        ) artifact_key join artifacts store_artifact on store_artifact.id = artifact_key.id))
        else g.from_id end as id offset 0
  ) endpoint_key join graph_nodes endpoint on endpoint.kind = endpoint_key.kind and endpoint.id = endpoint_key.id),
      ((select public.dispatch_viewer_reads_every_project())
        or (case g.from_kind when 'lens_block' then 'block' else g.from_kind end) in
          ('issue', 'artifact', 'ask', 'comment', 'message', 'component', 'result',
           'ask_block', 'comment_block', 'message_block', 'project', 'handoff', 'block'))
      and not public.dispatch_viewer_graph_node_recorded(
        (case g.from_kind when 'lens_block' then 'block' else g.from_kind end),
        case g.from_kind when 'artifact' then coalesce(
          case when g.kind = 'changed_by_run' then (
            select edge_artifact.ref_key from (select g.from_id as key offset 0) edge_key
            join artifacts edge_artifact on edge_artifact.ref_key = edge_key.key) end,
          (select store_artifact.ref_key from (
            select case when raw.address ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
              then raw.address::uuid end as id
            from (select g.from_id as address offset 0) raw offset 0
          ) artifact_key join artifacts store_artifact on store_artifact.id = artifact_key.id))
          else g.from_id end)))
  and (current_user <> 'dispatch_app' or (select public.dispatch_viewer_reads_every_project())
    or case (case g.to_kind when 'lens_block' then 'block' else g.to_kind end)
    when 'issue' then exists (
      select 1 from (select g.to_id as key offset 0) source_key
      join issues source_row on source_row.key = source_key.key offset 0)
    when 'artifact' then exists (
      select 1 from (select g.to_id as key offset 0) source_key
      join artifacts source_row on source_row.ref_key = source_key.key offset 0)
    when 'ask' then exists (
      select 1 from (
        select case when pg_input_is_valid(raw.address, 'uuid') then raw.address::uuid end as key
        from (select g.to_id as address offset 0) raw offset 0
      ) source_key join asks source_row on source_row.id = source_key.key offset 0)
    when 'comment' then exists (
      select 1 from (
        select case when pg_input_is_valid(raw.address, 'uuid') then raw.address::uuid end as key
        from (select g.to_id as address offset 0) raw offset 0
      ) source_key join comments source_row on source_row.id = source_key.key offset 0)
    when 'message' then exists (
      select 1 from (
        select case when pg_input_is_valid(raw.address, 'uuid') then raw.address::uuid end as key
        from (select g.to_id as address offset 0) raw offset 0
      ) source_key join messages source_row on source_row.id = source_key.key offset 0)
    when 'component' then exists (
      select 1 from (
        select split_part(raw.address, '/', 1) as project_key,
          case when strpos(raw.address, '/') > 0 then substr(raw.address, strpos(raw.address, '/') + 1) end as id
        from (select g.to_id as address offset 0) raw offset 0
      ) source_key join components source_row
        on source_row.project_key = source_key.project_key and source_row.id = source_key.id offset 0)
    when 'result' then exists (
      select 1 from (
        select case when pg_input_is_valid(raw.address, 'uuid') then raw.address::uuid end as key
        from (select g.to_id as address offset 0) raw offset 0
      ) source_key join check_results source_row on source_row.id = source_key.key offset 0)
    when 'project' then exists (
      select 1 from (select g.to_id as key offset 0) source_key
      join projects source_row on source_row.key = source_key.key offset 0)
    when 'handoff' then exists (
      select 1 from (
        select case when pg_input_is_valid(raw.address, 'uuid') then raw.address::uuid end as key
        from (select g.to_id as address offset 0) raw offset 0
      ) source_key join handoffs source_row on source_row.id = source_key.key offset 0)
    when 'block' then case when g.to_id like 'lens/%' then true else exists (
      select 1 from (select split_part(g.to_id, '#', 1) as key offset 0) source_key
      join artifacts source_parent on source_parent.ref_key = source_key.key offset 0) end
    when 'ask_block' then exists (
      select 1 from (select g.to_id as key offset 0) source_key
      join ask_blocks source_row on source_row.node_id = source_key.key
      join asks source_parent on source_parent.id = source_row.ask_id offset 0)
    when 'comment_block' then exists (
      select 1 from (select g.to_id as key offset 0) source_key
      join comment_blocks source_row on source_row.node_id = source_key.key
      join comments source_parent on source_parent.id = source_row.comment_id offset 0)
    when 'message_block' then exists (
      select 1 from (select g.to_id as key offset 0) source_key
      join message_blocks source_row on source_row.node_id = source_key.key
      join messages source_parent on source_parent.id = source_row.message_id offset 0)
    else true end)
  and (current_user <> 'dispatch_app'
    or g.to_kind = 'person' and g.kind in ('alias_of', 'answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by')
    or coalesce((select true from (
    select (case g.to_kind when 'lens_block' then 'block' else g.to_kind end) as kind, g.to_id as id offset 0
  ) endpoint_key join graph_nodes endpoint on endpoint.kind = endpoint_key.kind and endpoint.id = endpoint_key.id),
      ((select public.dispatch_viewer_reads_every_project())
        or (case g.to_kind when 'lens_block' then 'block' else g.to_kind end) in
          ('issue', 'artifact', 'ask', 'comment', 'message', 'component', 'result',
           'ask_block', 'comment_block', 'message_block', 'project', 'handoff', 'block'))
      and not public.dispatch_viewer_graph_node_recorded(
        (case g.to_kind when 'lens_block' then 'block' else g.to_kind end), g.to_id)));
