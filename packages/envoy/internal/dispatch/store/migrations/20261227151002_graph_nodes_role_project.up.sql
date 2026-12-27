-- pgmigrate:non-transactional
-- A new project must find the nodes of its roles, which can be written before it, without reading every other node.
create index concurrently if not exists graph_nodes_role_project
    on public.graph_nodes (upper(substring(id from '^legion-([a-z][a-z0-9]{1,9})-.'))) where kind = 'role';
