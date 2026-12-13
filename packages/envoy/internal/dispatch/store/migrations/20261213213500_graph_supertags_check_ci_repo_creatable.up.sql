-- Writer release: block schema 18 creates check's ci_repo, which version 14 reads.
-- A ci_repo names one GitHub repository as owner/repo, on a check with or without ci_check.
-- This release writes neither plan_role nor plan_task.issue, so a version raise by a change that
-- is not their writer keeps them staged: their creatable_since moves from 18 to 19.
--
-- This file follows 20261211210457_graph_supertags_plan_task_issue (schema 17) and requires it to
-- be applied first. It writes on the eight supertags and on plan_task/issue every field that file
-- left there, ask's waits_on_person among them, and changes only the version of each supertag,
-- from 17 to 18, and the creatable_since of plan_role and plan_task/issue, from 18 to 19. The
-- attribute node check/ci_repo already reads since 14 and creatable_since 18, so this file leaves
-- that node and its tuples as they are.
--
-- Bounded writes only: literal tuples and primary-key updates to the whole attributes of eight
-- type nodes and plan_task/issue. No existing application row is read or rewritten. The updates
-- take row locks on those nine schema nodes, which no route or command writes; reads continue.
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt and
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema cover the stored result.
-- This post-backfill migration runs once, not in the pre-backfill repeatability list.
--
-- Rolling deploy and rollback: a build of version 14 to 17 installs the store's schema at its own
-- version (pmdoc.Install, asOfVersion). It reads a document this release wrote ci_repo into,
-- edits it and holds the rule of ci_repo in it, and refuses a write that adds ci_repo to a
-- document that holds none. Roll back the image alone, leaving these rows and the migration
-- record. A return to this image applies nothing. One transaction publishes the new schema at
-- commit. All tuples retain history, use sentinel source_event 0 and this migration's writer;
-- now() orders them after earlier migrations.

update graph_nodes
set attributes = '{"block_type":true,"content":"block+","render":"host","version":18,"position":0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+ bullet_list?","render":"host","version":18,"position":1,"waits_on_person":true}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":18,"position":2,"since":3,"creatable_since":3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":18,"position":3,"since":3,"creatable_since":3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":18,"position":4,"since":3,"creatable_since":3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type":true,"content":"block+","render":"host","version":18,"position":5,"since":12,"creatable_since":15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":18,"position":6,"since":12,"creatable_since":15,"parents":["decision","ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type":true,"content":"block+","render":"host","version":18,"position":7,"since":13,"creatable_since":19}'::jsonb
where kind = 'supertag' and id = 'plan_role';

update graph_nodes
set attributes = '{"kind":"issue","since":17,"creatable_since":19,"name":"issue","store_name":"issue","position":9}'::jsonb
where kind = 'attribute' and id = 'plan_task/issue';

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag','callout','version','value','18',now(),'{"kind":"system","id":"block-schema-check-ci-repo-creatable"}'::jsonb,0,null,true),
       ('supertag','ask','version','value','18',now(),'{"kind":"system","id":"block-schema-check-ci-repo-creatable"}'::jsonb,0,null,true),
       ('supertag','requirement','version','value','18',now(),'{"kind":"system","id":"block-schema-check-ci-repo-creatable"}'::jsonb,0,null,true),
       ('supertag','plan_task','version','value','18',now(),'{"kind":"system","id":"block-schema-check-ci-repo-creatable"}'::jsonb,0,null,true),
       ('supertag','check','version','value','18',now(),'{"kind":"system","id":"block-schema-check-ci-repo-creatable"}'::jsonb,0,null,true),
       ('supertag','decision','version','value','18',now(),'{"kind":"system","id":"block-schema-check-ci-repo-creatable"}'::jsonb,0,null,true),
       ('supertag','reading','version','value','18',now(),'{"kind":"system","id":"block-schema-check-ci-repo-creatable"}'::jsonb,0,null,true),
       ('supertag','plan_role','version','value','18',now(),'{"kind":"system","id":"block-schema-check-ci-repo-creatable"}'::jsonb,0,null,true),
       ('supertag','plan_role','creatable_since','value','19',now(),'{"kind":"system","id":"block-schema-check-ci-repo-creatable"}'::jsonb,0,null,true),
       ('attribute','plan_task/issue','creatable_since','value','19',now(),'{"kind":"system","id":"block-schema-check-ci-repo-creatable"}'::jsonb,0,null,true);
