-- The way back of 20261222142100_graph_supertags_plan_task_workspace.up.sql: it leaves the block
-- schema's nodes and tuples as 20261222135742_graph_supertags_plan_task_needs left them, schema 21.
-- It deletes every tuple the up file's writer wrote and the plan_task/workspace attribute node,
-- puts the creation of plan_task/pull_request, plan_task/attests and the issue-tree form of
-- plan_task/needs back at 22, and moves the eight block types from 22 back to 21.
--
-- It deletes no row of schema_migrations. An operator who rolls the store back runs this file and
-- then deletes version 20261222142100 from schema_migrations, in one transaction, so that a later
-- boot of a build that holds the up file applies it again. A build of 21 then installs the store's
-- schema as it did before the up file; a document that holds workspace, which no build before 24
-- writes outside a test process, answers 409 DOC_NEWER_CONTENT there.
--
-- Bounded writes only, on schema rows that no route or command writes. The tuple delete names the
-- twelve sources the up file writes, so it reads graph_tuples by its source index rather than the
-- whole graph history, and the writer, so it keeps every tuple an earlier migration wrote there.
-- TestTheWorkspaceMigrationsWayBackLeavesTheSchemaAsTheNeedsMigrationLeftIt holds the result.

delete from graph_tuples
where who = '{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb
  and (from_kind, from_id) in (
    ('attribute', 'plan_task/workspace'), ('attribute', 'plan_task/pull_request'),
    ('attribute', 'plan_task/attests'), ('attribute', 'plan_task/needs'),
    ('supertag', 'callout'), ('supertag', 'ask'), ('supertag', 'requirement'), ('supertag', 'plan_task'),
    ('supertag', 'check'), ('supertag', 'decision'), ('supertag', 'reading'), ('supertag', 'plan_role'));

delete from graph_nodes
where kind = 'attribute' and id = 'plan_task/workspace';

update graph_nodes
set attributes = jsonb_set(attributes, '{creatable_since}', '22'::jsonb)
where kind = 'attribute' and id in ('plan_task/pull_request', 'plan_task/attests');

update graph_nodes
set attributes = jsonb_set(attributes, '{issue_tree_creatable_since}', '22'::jsonb)
where kind = 'attribute' and id = 'plan_task/needs';

update graph_nodes
set attributes = jsonb_set(attributes, '{version}', '21'::jsonb)
where kind = 'supertag' and attributes->>'block_type' = 'true'
  and id in ('callout', 'ask', 'requirement', 'plan_task', 'check', 'decision', 'reading', 'plan_role');
