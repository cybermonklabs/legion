-- Native node declarations come from the binary; the store's type versions select the
-- manifest it installs. Raising that version must not enable another feature's writer.
-- Whole attributes come from 20261211221433_graph_supertags_check_branches, and size's from
-- 20261212000635_graph_supertags_plan_task_size_creatable_19, with only version and still-staged
-- creatable_since values moved. Previously writable fields stay so.
-- This sorts after 20261213074229_comment_list_marks, so every earlier type row exists.
-- Updates address primary keys and inserts contain bare literal rows: no application row is read.
-- The question-map tuple triggers run only for copied_from to ask, not these value tuples.
-- Roll back the image alone, leaving the store and its recorded migration intact.
update graph_nodes set attributes = '{"block_type":true,"content":"block+","render":"host","version":19,"position":0}'::jsonb where kind = 'supertag' and id = 'callout';
update graph_nodes set attributes = '{"block_type":true,"content":"paragraph+ bullet_list?","render":"host","version":19,"position":1,"waits_on_person":true}'::jsonb where kind = 'supertag' and id = 'ask';
update graph_nodes set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":19,"position":2,"since":3,"creatable_since":3}'::jsonb where kind = 'supertag' and id = 'requirement';
update graph_nodes set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":19,"position":3,"since":3,"creatable_since":3}'::jsonb where kind = 'supertag' and id = 'plan_task';
update graph_nodes set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":19,"position":4,"since":3,"creatable_since":3}'::jsonb where kind = 'supertag' and id = 'check';
update graph_nodes set attributes = '{"block_type":true,"content":"block+","render":"host","version":19,"position":5,"since":12,"creatable_since":15}'::jsonb where kind = 'supertag' and id = 'decision';
update graph_nodes set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":19,"position":6,"since":12,"creatable_since":15,"parents":["decision","ask"]}'::jsonb where kind = 'supertag' and id = 'reading';
update graph_nodes set attributes = '{"block_type":true,"content":"block+","render":"host","version":19,"position":7,"since":13,"creatable_since":20}'::jsonb where kind = 'supertag' and id = 'plan_role';

update graph_nodes set attributes = '{"kind":"string","since":14,"creatable_since":20,"name":"ci_repo","store_name":"ci_repo","position":8}'::jsonb where kind = 'attribute' and id = 'check/ci_repo';
update graph_nodes set attributes = '{"kind":"string","since":18,"creatable_since":20,"name":"branches","store_name":"branches","position":9}'::jsonb where kind = 'attribute' and id = 'check/branches';
update graph_nodes set attributes = '{"kind":"issue","since":17,"creatable_since":20,"name":"issue","store_name":"issue","position":9}'::jsonb where kind = 'attribute' and id = 'plan_task/issue';
update graph_nodes set attributes = '{"kind":"minutes","since":16,"creatable_since":20,"name":"size","store_name":"size","position":6}'::jsonb where kind = 'attribute' and id = 'plan_task/size';

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag','callout','version','value','19',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','ask','version','value','19',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','requirement','version','value','19',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','plan_task','version','value','19',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','check','version','value','19',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','decision','version','value','19',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','reading','version','value','19',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','plan_role','version','value','19',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','plan_role','creatable_since','value','20',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('attribute','check/ci_repo','creatable_since','value','20',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('attribute','check/branches','creatable_since','value','20',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('attribute','plan_task/issue','creatable_since','value','20',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('attribute','plan_task/size','creatable_since','value','20',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true);
