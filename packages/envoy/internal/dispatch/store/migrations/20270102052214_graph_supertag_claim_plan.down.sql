-- Run after the last writer stops and no graph node uses the claim plan type.
delete from public.graph_tuples where from_kind = 'supertag' and from_id = 'claim_plan';
delete from public.graph_nodes where kind = 'supertag' and id = 'claim_plan';
delete from schema_migrations where version = 20270102052214;
