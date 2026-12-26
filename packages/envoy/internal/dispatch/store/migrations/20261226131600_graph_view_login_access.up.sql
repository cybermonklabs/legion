-- PostgreSQL checks EXECUTE on every function a plan names, even one a short circuit never calls,
-- so graph_edges cannot name the owner-run helper and stay readable to a login other than dispatch_app.
create function public.dispatch_viewer_graph_node_recorded(p_kind text, p_id text) returns boolean
language plpgsql stable security invoker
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
  helper constant text := 'dispatch_graph_node_recorded(';
  definition constant text := pg_get_viewdef('public.graph_edges'::regclass, true);
begin
  if length(definition) - length(replace(definition, helper, '')) <> 2 * length(helper) then
    raise exception 'graph_edges must name % once for each endpoint', helper;
  end if;
  execute 'create or replace view public.graph_edges with (security_invoker = true) as '
    || replace(definition, helper, 'dispatch_viewer_graph_node_recorded(');
end
$$;
