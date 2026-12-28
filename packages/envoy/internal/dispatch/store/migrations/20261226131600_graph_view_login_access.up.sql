-- PostgreSQL checks EXECUTE on every function a plan names; a short circuit cannot hide private helpers.
-- Endpoint policies now cover the source and stored copy, so the view needs no private viewer helper.
-- Computing lookup keys behind OFFSET 0 leaves only plain-column comparisons below each row-security barrier.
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

do $$
declare
  definition constant text := pg_get_viewdef('public.graph_edges'::regclass, true);
  boundary constant text := E') g\n';
  boundary_at constant integer := strpos(definition, boundary);
  helper constant text := 'dispatch_graph_node_recorded(';
  unprotected text[];
begin
  select array_agg(c.relname order by c.relname) into unprotected
  from pg_class c
  where c.oid = any(array[
    'public.issues'::regclass, 'public.artifacts'::regclass, 'public.asks'::regclass,
    'public.comments'::regclass, 'public.messages'::regclass, 'public.components'::regclass,
    'public.check_results'::regclass, 'public.projects'::regclass, 'public.handoffs'::regclass,
    'public.ask_blocks'::regclass, 'public.comment_blocks'::regclass,
    'public.message_blocks'::regclass, 'public.graph_nodes'::regclass
  ]) and (not c.relrowsecurity or not exists (
    select 1 from pg_policy p
    where p.polrelid = c.oid and p.polname = case c.relname when 'issues' then 'issue_viewer' else 'dispatch_row_security' end
      and (select oid from pg_roles where rolname = 'dispatch_app') = any(p.polroles)
      and p.polcmd in ('r', '*') and p.polqual is not null
  ));
  if unprotected is not null then
    raise exception 'graph_edges requires endpoint row-security policies on %', unprotected;
  end if;
  if boundary_at = 0 or strpos(substr(definition, boundary_at + length(boundary)), boundary) <> 0
    or length(definition) - length(replace(definition, helper, '')) <> 2 * length(helper) then
    raise exception 'graph_edges must have one g wrapper and one private presence probe per endpoint';
  end if;
  execute 'create or replace view public.graph_edges with (security_invoker = true) as '
    || substr(definition, 1, boundary_at + length(boundary) - 1)
    || $guards$
where
  (current_user <> 'dispatch_app' or case (case g.from_kind when 'lens_block' then 'block' else g.from_kind end)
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
  and coalesce((select true from (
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
    current_user <> 'dispatch_app' or (
      (case g.from_kind when 'lens_block' then 'block' else g.from_kind end) in
        ('issue', 'artifact', 'ask', 'comment', 'message', 'component', 'result',
         'ask_block', 'comment_block', 'message_block', 'project', 'handoff', 'block')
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
  and (current_user <> 'dispatch_app' or case (case g.to_kind when 'lens_block' then 'block' else g.to_kind end)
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
  and coalesce((select true from (
    select (case g.to_kind when 'lens_block' then 'block' else g.to_kind end) as kind, g.to_id as id offset 0
  ) endpoint_key join graph_nodes endpoint on endpoint.kind = endpoint_key.kind and endpoint.id = endpoint_key.id),
    current_user <> 'dispatch_app' or (
      (case g.to_kind when 'lens_block' then 'block' else g.to_kind end) in
        ('issue', 'artifact', 'ask', 'comment', 'message', 'component', 'result',
         'ask_block', 'comment_block', 'message_block', 'project', 'handoff', 'block')
      and not public.dispatch_viewer_graph_node_recorded(
        (case g.to_kind when 'lens_block' then 'block' else g.to_kind end), g.to_id)));
$guards$;
end
$$;
