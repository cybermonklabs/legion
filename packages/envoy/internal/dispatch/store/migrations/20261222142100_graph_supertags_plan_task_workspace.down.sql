-- The way back of 20261222142100_graph_supertags_plan_task_workspace.up.sql: it leaves the block
-- schema a reader reads (pmdoc/schemanodes.Read) as 20261222135742_graph_supertags_plan_task_needs
-- left it, schema 21. The store is append-only (graphstore's TestNoMigrationDeletesANodeOrATuple),
-- so it deletes no node and no tuple. It marks the plan_task/workspace attribute node gone and
-- retracts its attribute_of tuple with one whose asserted is false, puts the creation of
-- plan_task/pull_request, plan_task/attests and the issue-tree form of plan_task/needs back at 22,
-- and moves the eight block types from 22 back to 21. Each change goes with the tuple that states
-- it, under the up file's writer, as the up file states its own.
--
-- It deletes no row of schema_migrations. An operator who rolls the store back runs this file and
-- then deletes version 20261222142100 from schema_migrations, in one transaction, so that a later
-- boot of a build that holds the up file applies it again; the up file's node insert makes the
-- gone node live again. A build of 21 then installs the store's schema as it did before the up
-- file; a document that holds workspace, which no build before 24 writes outside a test process,
-- answers 409 DOC_NEWER_CONTENT there.
--
-- Bounded writes only, on schema rows that no route or command writes: primary-key updates of
-- twelve nodes and thirteen literal tuples.
-- TestTheWorkspaceMigrationsWayBackLeavesTheSchemaAsTheNeedsMigrationLeftIt holds the result.

update graph_nodes
set state = 'gone'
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

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute','plan_task/workspace','state','value','gone',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','attribute_of','supertag','plan_task',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,false),
       ('attribute','plan_task/pull_request','creatable_since','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/attests','creatable_since','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/needs','issue_tree_creatable_since','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','callout','version','value','21',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','ask','version','value','21',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','requirement','version','value','21',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','plan_task','version','value','21',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','check','version','value','21',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','decision','version','value','21',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','reading','version','value','21',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','plan_role','version','value','21',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true);
