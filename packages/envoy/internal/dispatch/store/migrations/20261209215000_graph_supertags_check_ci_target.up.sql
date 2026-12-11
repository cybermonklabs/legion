-- Reader-first target selectors: schema 16 reads ci_target, ci_test and ci_config; 17
-- creates them. This release is not the writer of plan_role or ci_repo, so
-- their creation stays staged by moving 16 to 17. Existing documents remain
-- readable and editable without admitting creation of any staged element.
--
-- This moves every block type to version 16, keeps ask's waits_on_person, which
-- 20261203111020 wrote, and adds check/ci_target, check/ci_test and
-- check/ci_config as literal attribute nodes and tuples. Those three, plan_role
-- and ci_repo stay uncreatable until 17, so this release creates no document
-- content that requires schema 17.
-- Only migrations write supertag and attribute nodes. Every update below is one
-- primary-key write to a complete literal value: each of the nine existing
-- nodes it updates carries its complete prior attributes from the preceding type
-- migrations, and the update changes only version or creatable_since. The three
-- new attribute ids have no prior writer. The literal tuple inserts append the
-- changed facts at this transaction's time without rewriting history; earlier
-- values remain in it. This migration reads no application row and refuses or
-- rewrites no existing document.
--
-- Rollback is the earlier image alone. Keep the schema nodes, tuples and
-- migration record. Older builds project the stored schema to their supported
-- version (pmdoc.Install) and refuse unknown document content rather than
-- deleting it. This release never creates the new selectors in a new document.

insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event)
values
('attribute','check/ci_target','attribute','project','live','{"kind":"string","since":16,"creatable_since":17,"name":"ci_target","store_name":"ci_target","position":9}'::jsonb,now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0),
('attribute','check/ci_test','attribute','project','live','{"kind":"string","since":16,"creatable_since":17,"name":"ci_test","store_name":"ci_test","position":10}'::jsonb,now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0),
('attribute','check/ci_config','attribute','project','live','{"kind":"string","since":16,"creatable_since":17,"name":"ci_config","store_name":"ci_config","position":11}'::jsonb,now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0);

update graph_nodes set attributes='{"block_type":true,"content":"block+","render":"host","version":16,"position":0}'::jsonb where kind='supertag' and id='callout';
update graph_nodes set attributes='{"block_type":true,"content":"paragraph+ bullet_list?","render":"host","version":16,"position":1,"waits_on_person":true}'::jsonb where kind='supertag' and id='ask';
update graph_nodes set attributes='{"block_type":true,"content":"paragraph+","render":"host","version":16,"position":2,"since":3,"creatable_since":3}'::jsonb where kind='supertag' and id='requirement';
update graph_nodes set attributes='{"block_type":true,"content":"paragraph+","render":"host","version":16,"position":3,"since":3,"creatable_since":3}'::jsonb where kind='supertag' and id='plan_task';
update graph_nodes set attributes='{"block_type":true,"content":"paragraph+","render":"host","version":16,"position":4,"since":3,"creatable_since":3}'::jsonb where kind='supertag' and id='check';
update graph_nodes set attributes='{"block_type":true,"content":"block+","render":"host","version":16,"position":5,"since":12,"creatable_since":15}'::jsonb where kind='supertag' and id='decision';
update graph_nodes set attributes='{"block_type":true,"content":"paragraph+","render":"host","version":16,"position":6,"since":12,"creatable_since":15,"parents":["decision","ask"]}'::jsonb where kind='supertag' and id='reading';
update graph_nodes set attributes='{"block_type":true,"content":"block+","render":"host","version":16,"position":7,"since":13,"creatable_since":17}'::jsonb where kind='supertag' and id='plan_role';
update graph_nodes set attributes='{"kind":"string","since":14,"creatable_since":17,"name":"ci_repo","store_name":"ci_repo","position":8}'::jsonb where kind='attribute' and id='check/ci_repo';

insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,legacy_source_seq,asserted)
values
('attribute','check/ci_target','state','value','live',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_target','visibility','value','project',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_target','attribute_of','supertag','check',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_target','kind','value','string',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_target','name','value','ci_target',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_target','store_name','value','ci_target',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_target','position','value','9',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_target','since','value','16',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_target','creatable_since','value','17',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_test','state','value','live',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_test','visibility','value','project',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_test','attribute_of','supertag','check',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_test','kind','value','string',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_test','name','value','ci_test',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_test','store_name','value','ci_test',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_test','position','value','10',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_test','since','value','16',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_test','creatable_since','value','17',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_config','state','value','live',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_config','visibility','value','project',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_config','attribute_of','supertag','check',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_config','kind','value','string',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_config','name','value','ci_config',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_config','store_name','value','ci_config',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_config','position','value','11',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_config','since','value','16',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_config','creatable_since','value','17',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('attribute','check/ci_repo','creatable_since','value','17',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('supertag','callout','version','value','16',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('supertag','ask','version','value','16',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('supertag','requirement','version','value','16',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('supertag','plan_task','version','value','16',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('supertag','check','version','value','16',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('supertag','decision','version','value','16',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('supertag','reading','version','value','16',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('supertag','plan_role','version','value','16',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true),
('supertag','plan_role','creatable_since','value','17',now(),'{"kind":"system","id":"block-schema-check-ci-target"}'::jsonb,0,null,true);
