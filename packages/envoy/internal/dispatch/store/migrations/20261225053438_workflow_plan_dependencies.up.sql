-- pgmigrate:non-transactional
-- Index original task and child issue dependencies held by plan versions for reverse lookups.
create index concurrently if not exists workflow_nodes_plan_dependencies
    on workflow_nodes using gin (attributes jsonb_path_ops) where kind = 'plan';
