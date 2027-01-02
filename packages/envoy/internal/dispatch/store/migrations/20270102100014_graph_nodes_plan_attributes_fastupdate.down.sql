set local lock_timeout = '500ms';
alter index if exists public.graph_nodes_plan_attributes reset (fastupdate);
delete from public.schema_migrations where version = 20270102100014;
