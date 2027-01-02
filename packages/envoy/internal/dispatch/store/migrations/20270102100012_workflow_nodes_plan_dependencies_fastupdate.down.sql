set local lock_timeout = '500ms';
alter index public.workflow_nodes_plan_dependencies reset (fastupdate);
delete from public.schema_migrations where version = 20270102100012;
