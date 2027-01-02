-- 20270102070350_graph_nodes_issue_project.up.sql — a work record gets its project also from an older server.
--
-- graph_nodes holds the project of each node, by which the graph decides who may read it. This release
-- writes it with the node. A server of the release before writes the node through the view workflow_nodes,
-- which the next file makes, and that view does not take a project. It also names the issue only in the
-- statement after the one that makes the node. graph_copy_store_node has set the project for it until now,
-- and this trigger does so from then on.
--
-- It fills a project that is missing and replaces none. The function runs as its owner, because the writer
-- of a node need not be able to read every issue.
set local lock_timeout = '500ms';

create function public.graph_node_issue_project() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  new.project_key := (select i.project_key from public.issues i where i.key = new.attributes->>'issue');
  return new;
end
$$;
revoke execute on function public.graph_node_issue_project() from public;

create trigger graph_node_issue_project before insert or update of attributes on public.graph_nodes
  for each row when (new.project_key is null and new.attributes ? 'issue' and
    new.kind in ('step', 'plan', 'milestone', 'attestation', 'attestation_run', 'pull_request_attestation'))
  execute function public.graph_node_issue_project();
