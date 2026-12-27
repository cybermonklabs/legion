-- dispatch_graph_node_recorded for a list: which of the nodes named exist, also where a policy hides them from the
-- caller. A read that counts thousands of blocks asks once for all of them.
create function public.dispatch_graph_nodes_recorded(p_kind text, p_ids text[]) returns table (id text)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select n.id from public.graph_nodes n where n.kind = p_kind and n.id = any(p_ids)
$$;

revoke all on function public.dispatch_graph_nodes_recorded(text, text[]) from public;
grant execute on function public.dispatch_graph_nodes_recorded(text, text[]) to dispatch_app;
