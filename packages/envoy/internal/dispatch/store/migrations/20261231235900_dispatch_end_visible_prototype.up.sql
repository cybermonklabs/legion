-- INFRA-9347 prototype, on a scratch ref and not for merge. refs.visibleEnd's predicate over an
-- end of an edge of any kind ("visibility predicate: every kind") as one function, so the
-- planner plans a call at each site where it planned a read of graph_nodes. The body is
-- refs.visibleWhere over end_kind, end_id and end_viewer as the registry renders it.
-- PLANT: the body answers true for every node, so a node reserved for its author shows to all.
create function dispatch_end_visible(end_kind text, end_id text, end_viewer jsonb) returns boolean
  language plpgsql stable parallel safe
as $fn$
begin
  return true;
end
$fn$;
