-- Reader release: block schema 17 reads plan_task.issue; this file set its creation at 18, and
-- 20261211221433 later moved it to 19.
-- The issue scalar is exactly an issue's address, dispatch://<KEY>; pmdoc's
-- validateIssueReference refuses every other form. It may name a different child issue.
-- Document writing creates no execution assignment. Only a later writer release activates it.
-- Every unrelated schema raise must defer still-staged elements to its version plus one.
-- This release also defers plan_role and check.ci_repo from 17 to 18; it activates neither.
--
-- This file follows 20261210181500_graph_supertags_plan_task_size_skills_docs (schema 16) and
-- requires it to be applied first. It writes on the eight supertags and check/ci_repo every
-- field that file left there, ask's waits_on_person among them, and changes only the version
-- of each supertag, from 16 to 17, and the creatable_since of plan_role and check/ci_repo, from
-- 17 to 18. The issue attribute node follows plan_task/docs at position 9; size, skills and docs
-- stay at positions 6, 7 and 8 as that file wrote them.
--
-- Bounded writes only: one new attribute node, literal tuples and primary-key updates to the
-- whole attributes of eight type nodes and check/ci_repo. No existing application row is read.
-- The updates take row locks on those nine schema nodes, which no route or command writes;
-- reads continue. No existing application row is rewritten.
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt and
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema cover the stored result.
-- This post-backfill migration runs once, not in the pre-backfill repeatability list.
--
-- Rolling deploy and rollback: an older build filters issue out before closed-kind validation
-- (pmdoc.Install/asOfVersion). It serves legacy documents and refuses stored issue content with
-- DOC_NEWER_CONTENT. Roll back the image alone, leaving these additive rows and migration record.
-- Never run an incapable writer over activated content. A return to this image applies nothing.
-- One transaction publishes the new schema at commit. All tuples retain history, use sentinel
-- source_event 0 and this migration's writer; now() orders them after earlier migrations.
-- replaces: 20261211210457_graph_supertags_plan_task_issue.up.sql sha256:be0045070e748f708182a7e94879828616bb138e8977f22787b418c18e9f47f7
-- replaces: 20261211210457_graph_supertags_plan_task_issue.up.sql sha256:6fbe60dc34d0c4d6ca1e949b0e218ffb0934f0743480cb7d0b8d1cd2b19ed5f9

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/issue', 'attribute', 'project', 'live',
        '{"kind":"issue","since":17,"creatable_since":18,"name":"issue","store_name":"issue","position":9}'::jsonb,
        now(), '{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb, 0);

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute','plan_task/issue','state','value','live',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('attribute','plan_task/issue','visibility','value','project',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('attribute','plan_task/issue','attribute_of','supertag','plan_task',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('attribute','plan_task/issue','kind','value','issue',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('attribute','plan_task/issue','since','value','17',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('attribute','plan_task/issue','creatable_since','value','18',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('attribute','plan_task/issue','name','value','issue',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('attribute','plan_task/issue','store_name','value','issue',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('attribute','plan_task/issue','position','value','9',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true);

update graph_nodes
set attributes = '{"block_type":true,"content":"block+","render":"host","version":17,"position":0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+ bullet_list?","render":"host","version":17,"position":1,"waits_on_person":true}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":17,"position":2,"since":3,"creatable_since":3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":17,"position":3,"since":3,"creatable_since":3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":17,"position":4,"since":3,"creatable_since":3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type":true,"content":"block+","render":"host","version":17,"position":5,"since":12,"creatable_since":15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":17,"position":6,"since":12,"creatable_since":15,"parents":["decision","ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type":true,"content":"block+","render":"host","version":17,"position":7,"since":13,"creatable_since":18}'::jsonb
where kind = 'supertag' and id = 'plan_role';

update graph_nodes
set attributes = '{"kind":"string","since":14,"creatable_since":18,"name":"ci_repo","store_name":"ci_repo","position":8}'::jsonb
where kind = 'attribute' and id = 'check/ci_repo';

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag','callout','version','value','17',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('supertag','ask','version','value','17',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('supertag','requirement','version','value','17',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('supertag','plan_task','version','value','17',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('supertag','check','version','value','17',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('supertag','decision','version','value','17',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('supertag','reading','version','value','17',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('supertag','plan_role','version','value','17',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('supertag','plan_role','creatable_since','value','18',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true),
       ('attribute','check/ci_repo','creatable_since','value','18',now(),'{"kind":"system","id":"block-schema-plan-task-issue"}'::jsonb,0,null,true);
