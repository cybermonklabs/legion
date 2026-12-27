-- Run by hand outside a transaction. Without this index the insert of a project reads every graph node.
drop index concurrently if exists public.graph_nodes_role_project;
