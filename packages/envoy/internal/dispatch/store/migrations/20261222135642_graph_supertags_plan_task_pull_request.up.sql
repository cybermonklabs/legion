-- Block schema 20 reads plan_task.pull_request (owner/repo#N) and plan_task.attests (tasks in
-- the same document). Creation stays at 22 so schema 21 can add readers without enabling either.
-- An unrelated raise to 22 or later must defer creation until the writer release.
--
-- This migration follows 20261220103500_graph_supertags_version_19. It adds two attribute
-- nodes, places attests after needs, and raises the version on every block supertag. The
-- matching tuples retain the schema's history. Only migrations write the named schema nodes.
-- These bounded updates lock only schema rows. On a store that carries the backlink-count
-- triggers (20261221015408, 20261221015409), the two attribute nodes, their attribute_of tuples
-- and the eight position moves each mark every kept backlink count stale (backlink_pending
-- 'everything'), as a new block[] link kind needs, so ask reads count live until the count
-- workers fill the counts again.
--
-- An earlier build installs the store's schema at its own version, without these attributes.
-- It reads and writes documents that lack them and refuses newer stored content with
-- DOC_NEWER_CONTENT. Roll back the image alone, leaving the schema rows in place.

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/pull_request', 'attribute', 'project', 'live',
        '{"kind":"string","since":20,"creatable_since":22,"name":"pull_request","store_name":"pull_request","position":11}'::jsonb,
        now(), '{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb, 0),
       ('attribute', 'plan_task/attests', 'attribute', 'project', 'live',
        '{"kind":"block[]","targets":["plan_task"],"scope":"document","since":20,"creatable_since":22,"name":"attests","store_name":"attests","position":2}'::jsonb,
        now(), '{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb, 0);

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute','plan_task/pull_request','state','value','live',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/pull_request','visibility','value','project',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/pull_request','attribute_of','supertag','plan_task',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/pull_request','kind','value','string',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/pull_request','since','value','20',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/pull_request','creatable_since','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/pull_request','name','value','pull_request',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/pull_request','store_name','value','pull_request',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/pull_request','position','value','11',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/attests','state','value','live',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/attests','visibility','value','project',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/attests','attribute_of','supertag','plan_task',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/attests','kind','value','block[]',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/attests','targets','value','["plan_task"]',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/attests','scope','value','document',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/attests','since','value','20',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/attests','creatable_since','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/attests','name','value','attests',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/attests','store_name','value','attests',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('attribute','plan_task/attests','position','value','2',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true);

with moved as (
    update graph_nodes as node
    set attributes = jsonb_set(node.attributes, '{position}', to_jsonb(positions.ordinal))
    from (values ('plan_task/steps', 3), ('plan_task/parent', 4), ('plan_task/owner', 5), ('plan_task/merges', 6),
                 ('plan_task/size', 7), ('plan_task/skills', 8), ('plan_task/docs', 9), ('plan_task/issue', 10)) as positions(id, ordinal)
    where node.kind = 'attribute' and node.id = positions.id
    returning node.id, positions.ordinal
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', id, 'position', 'value', ordinal::text, now(),
       '{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb, 0, null, true
from moved order by ordinal;

update graph_nodes
set attributes = '{"block_type":true,"content":"block+","render":"host","version":20,"position":0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+ bullet_list?","render":"host","version":20,"position":1,"waits_on_person":true}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":20,"position":2,"since":3,"creatable_since":3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":20,"position":3,"since":3,"creatable_since":3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":20,"position":4,"since":3,"creatable_since":3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type":true,"content":"block+","render":"host","version":20,"position":5,"since":12,"creatable_since":15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":20,"position":6,"since":12,"creatable_since":15,"parents":["decision","ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type":true,"content":"block+","render":"host","version":20,"position":7,"since":13,"creatable_since":19}'::jsonb
where kind = 'supertag' and id = 'plan_role';

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag','callout','version','value','20',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('supertag','ask','version','value','20',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('supertag','requirement','version','value','20',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('supertag','plan_task','version','value','20',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('supertag','check','version','value','20',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('supertag','decision','version','value','20',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('supertag','reading','version','value','20',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true),
       ('supertag','plan_role','version','value','20',now(),'{"kind":"system","id":"block-schema-plan-task-pull-request"}'::jsonb,0,null,true);
