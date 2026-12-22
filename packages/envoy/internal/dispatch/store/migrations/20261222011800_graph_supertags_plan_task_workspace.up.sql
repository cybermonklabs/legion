-- Reader release: block schema 22 reads plan_task.workspace, where a task works, an enum of
-- "issue", "worktree" and "pod" with no default; creation stays at 23, the writer raise. No build
-- creates it before every Legion daemon that reads plans from Dispatch places a task by it: an
-- older daemon ignores the attribute and would put the task in a working copy it chooses itself.
-- Every unrelated schema raise must defer still-staged elements to its version plus one.
-- Every other element keeps its numbers, and none becomes creatable.
--
-- This file follows 20261220103500_graph_supertags_version_19 and requires it to be applied
-- first. It writes on the eight supertags every field that file left there, ask's
-- waits_on_person and plan_role's creatable_since 19 among them, and changes only the version of
-- each, from 19 to 22. Versions 20 and 21 are left to two other schema raises; one that lands
-- after this file takes a version above 22 and, as every unrelated raise does with a staged
-- element, moves workspace's creatable_since to its own version plus one, keeping since 22. The
-- workspace attribute node follows plan_task/issue at position 10.
--
-- Bounded writes only: one new attribute node, literal tuples and primary-key updates to the
-- whole attributes of the eight type nodes. No existing application row is read or rewritten.
-- The updates take row locks on those eight schema nodes, which no route or command writes;
-- reads continue.
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt and
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema cover the stored result.
-- This post-backfill migration runs once, not in the pre-backfill repeatability list; a second
-- run by hand stops at the attribute node's primary key and writes nothing.
--
-- Rolling deploy and rollback: a build of 19 installs this store's schema at its own version and
-- filters workspace out (pmdoc.Install, asOfVersion). It reads and writes every document that
-- holds none, and refuses one that holds it with DOC_NEWER_CONTENT. No build before 23 creates
-- workspace outside a test process, so no document a deployment serves holds one before then.
-- Roll back the image alone, leaving these additive rows and the migration record; a return to
-- this image applies nothing. One transaction publishes the new schema at commit. All tuples
-- retain history, use sentinel source_event 0 and this migration's writer; now() orders them
-- after earlier migrations. Its attribute node and attribute_of tuple mark every ask's kept
-- backlink count stale (the triggers of 20261221015408 and 20261221015409), so each ask read
-- counts its backlinks live until the kept-counts worker recounts it.

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/workspace', 'attribute', 'project', 'live',
        '{"kind":"enum","choices":["issue","worktree","pod"],"since":22,"creatable_since":23,"name":"workspace","store_name":"workspace","position":10}'::jsonb,
        now(), '{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb, 0);

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute','plan_task/workspace','state','value','live',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','visibility','value','project',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','attribute_of','supertag','plan_task',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','kind','value','enum',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','choices','value','["issue", "worktree", "pod"]',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','since','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','creatable_since','value','23',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','name','value','workspace',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','store_name','value','workspace',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','position','value','10',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true);

update graph_nodes
set attributes = '{"block_type":true,"content":"block+","render":"host","version":22,"position":0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+ bullet_list?","render":"host","version":22,"position":1,"waits_on_person":true}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":22,"position":2,"since":3,"creatable_since":3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":22,"position":3,"since":3,"creatable_since":3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":22,"position":4,"since":3,"creatable_since":3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type":true,"content":"block+","render":"host","version":22,"position":5,"since":12,"creatable_since":15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":22,"position":6,"since":12,"creatable_since":15,"parents":["decision","ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type":true,"content":"block+","render":"host","version":22,"position":7,"since":13,"creatable_since":19}'::jsonb
where kind = 'supertag' and id = 'plan_role';

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag','callout','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','ask','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','requirement','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','plan_task','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','check','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','decision','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','reading','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','plan_role','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true);
