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
