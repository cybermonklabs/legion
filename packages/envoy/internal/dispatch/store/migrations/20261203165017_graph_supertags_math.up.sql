-- Read math nodes at schema 15. Creation remains staged until schema 16.
-- Native node declarations come from the binary. The store's supertag versions
-- select the manifest version it installs. Keep every previously staged element
-- staged: raising this version must not enable another feature's writer.
-- These primary-key updates and literal inserts follow the bounded-write rule.
-- Apply legion-envoy-v35.108.0 first: it is the first release containing
-- 20261202010918_pull_request_link_reads, whose CREATE SEQUENCE takes bounded-write
-- admission from every later migration while it is pending in the same census.
-- This migration follows it over a store where it is already applied, as
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema proves.
-- It is numbered below 20261203165018_question_map_revisions on purpose, as
-- 20261125125701 is below 20261125125703_btree_gin: when both are pending in one
-- census, this one comes first, so no earlier pending migration touches graph_nodes
-- or graph_tuples with more than bounded writes.
-- A store that applied the question map first meets its reviewed triggers instead
-- (TestTheMathTypeMigrationAfterTheQuestionMapIsAdmittedBesideItsReviewedTriggers).
-- Roll back the image alone; leave the store and its recorded migration intact.
update graph_nodes set attributes = '{"block_type":true,"content":"block+","render":"host","version":15,"position":0}'::jsonb where kind = 'supertag' and id = 'callout';
update graph_nodes set attributes = '{"block_type":true,"content":"paragraph+ bullet_list?","render":"host","version":15,"position":1}'::jsonb where kind = 'supertag' and id = 'ask';
update graph_nodes set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":15,"position":2,"since":3,"creatable_since":3}'::jsonb where kind = 'supertag' and id = 'requirement';
update graph_nodes set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":15,"position":3,"since":3,"creatable_since":3}'::jsonb where kind = 'supertag' and id = 'plan_task';
update graph_nodes set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":15,"position":4,"since":3,"creatable_since":3}'::jsonb where kind = 'supertag' and id = 'check';
update graph_nodes set attributes = '{"block_type":true,"content":"block+","render":"host","version":15,"position":5,"since":12,"creatable_since":16}'::jsonb where kind = 'supertag' and id = 'decision';
update graph_nodes set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":15,"position":6,"since":12,"creatable_since":16,"parents":["decision","ask"]}'::jsonb where kind = 'supertag' and id = 'reading';
update graph_nodes set attributes = '{"block_type":true,"content":"block+","render":"host","version":15,"position":7,"since":13,"creatable_since":16}'::jsonb where kind = 'supertag' and id = 'plan_role';

update graph_nodes set attributes = '{"kind":"enum","choices":["low","medium","high"],"since":12,"creatable_since":16,"name":"uncertainty","store_name":"uncertainty","position":0}'::jsonb where kind = 'attribute' and id = 'decision/uncertainty';
update graph_nodes set attributes = '{"kind":"string","since":12,"creatable_since":16,"name":"uncertainty_reason","store_name":"uncertainty_reason","position":1}'::jsonb where kind = 'attribute' and id = 'decision/uncertainty_reason';
update graph_nodes set attributes = '{"kind":"block[]","since":12,"creatable_since":16,"name":"shaped","store_name":"shaped","position":2}'::jsonb where kind = 'attribute' and id = 'decision/shaped';
update graph_nodes set attributes = '{"kind":"ask","since":12,"creatable_since":16,"name":"from_ask","store_name":"from_ask","position":3}'::jsonb where kind = 'attribute' and id = 'decision/from_ask';
update graph_nodes set attributes = '{"kind":"bool","default":false,"since":12,"creatable_since":16,"name":"replaced","store_name":"replaced","position":4}'::jsonb where kind = 'attribute' and id = 'decision/replaced';
update graph_nodes set attributes = '{"kind":"actor","server":true,"markdown":false,"since":12,"creatable_since":16,"name":"decided_by","store_name":"decided_by","position":5}'::jsonb where kind = 'attribute' and id = 'decision/decided_by';
update graph_nodes set attributes = '{"kind":"actor","server":true,"markdown":false,"since":12,"creatable_since":16,"name":"kept_by","store_name":"kept_by","position":6}'::jsonb where kind = 'attribute' and id = 'decision/kept_by';
update graph_nodes set attributes = '{"kind":"string","server":true,"markdown":false,"since":12,"creatable_since":16,"name":"kept_text_sum","store_name":"kept_text_sum","position":7}'::jsonb where kind = 'attribute' and id = 'decision/kept_text_sum';
update graph_nodes set attributes = '{"kind":"block[]","since":12,"creatable_since":16,"name":"shaped","store_name":"shaped","position":10}'::jsonb where kind = 'attribute' and id = 'ask/shaped';
update graph_nodes set attributes = '{"kind":"string","since":14,"creatable_since":16,"name":"ci_repo","store_name":"ci_repo","position":8}'::jsonb where kind = 'attribute' and id = 'check/ci_repo';

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag','callout','version','value','15',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','ask','version','value','15',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','requirement','version','value','15',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','plan_task','version','value','15',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','check','version','value','15',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','decision','version','value','15',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','reading','version','value','15',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','plan_role','version','value','15',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','decision','creatable_since','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','reading','creatable_since','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','plan_role','creatable_since','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('attribute','decision/uncertainty','creatable_since','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('attribute','decision/uncertainty_reason','creatable_since','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('attribute','decision/shaped','creatable_since','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('attribute','decision/from_ask','creatable_since','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('attribute','decision/replaced','creatable_since','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('attribute','decision/decided_by','creatable_since','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('attribute','decision/kept_by','creatable_since','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('attribute','decision/kept_text_sum','creatable_since','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('attribute','ask/shaped','creatable_since','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('attribute','check/ci_repo','creatable_since','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true);
