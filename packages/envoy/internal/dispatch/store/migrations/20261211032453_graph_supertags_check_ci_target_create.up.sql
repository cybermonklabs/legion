-- Schema 17 creates check's ci_target, ci_test and ci_config, which schema 16
-- already reads. Keep their since 16 / creatable_since 17 boundary unchanged.
-- This release writes neither plan_role nor ci_repo, so move only their
-- creation gates from 17 to 18, preserving their since values and all other facts.
--
-- Apply the reader release holding 20261209215000_graph_supertags_check_ci_target
-- and 20261209215100_ci_target_reports before this release, so every live build
-- reads the selectors this one creates. The deployment must also have applied
-- legion-envoy-v35.152.0 through 20261209083726_primary_version_issue_lock_order
-- before that reader release. While pending, the create sequences of
-- 20261129073743 and 20261202010918, the question-map triggers of 20261203165024
-- and 20261203165025, the function and trigger changes through 20261209083726,
-- and the function and triggers of 20261209215100 take the census's bounded-write
-- admission of graph_nodes or graph_tuples from later migrations.
--
-- Every update is one primary-key write to the complete literal attributes the
-- reader migration left, changing only version or creatable_since. In particular,
-- ask keeps waits_on_person. Only migrations write these type nodes. The literal
-- tuples append each changed fact at this transaction's time without changing
-- earlier history. No document or backfilled application node is rewritten.
--
-- Rollback is the reader image alone. Keep the schema nodes, tuples and migration
-- record. The reader projects the stored schema to its supported version
-- (pmdoc.Install), reads and edits stored selectors, and refuses their creation.
-- A pre-reader build refuses unknown content rather than deleting it.

update graph_nodes set attributes='{"block_type":true,"content":"block+","render":"host","version":17,"position":0}'::jsonb where kind='supertag' and id='callout';
update graph_nodes set attributes='{"block_type":true,"content":"paragraph+ bullet_list?","render":"host","version":17,"position":1,"waits_on_person":true}'::jsonb where kind='supertag' and id='ask';
update graph_nodes set attributes='{"block_type":true,"content":"paragraph+","render":"host","version":17,"position":2,"since":3,"creatable_since":3}'::jsonb where kind='supertag' and id='requirement';
update graph_nodes set attributes='{"block_type":true,"content":"paragraph+","render":"host","version":17,"position":3,"since":3,"creatable_since":3}'::jsonb where kind='supertag' and id='plan_task';
update graph_nodes set attributes='{"block_type":true,"content":"paragraph+","render":"host","version":17,"position":4,"since":3,"creatable_since":3}'::jsonb where kind='supertag' and id='check';
update graph_nodes set attributes='{"block_type":true,"content":"block+","render":"host","version":17,"position":5,"since":12,"creatable_since":15}'::jsonb where kind='supertag' and id='decision';
update graph_nodes set attributes='{"block_type":true,"content":"paragraph+","render":"host","version":17,"position":6,"since":12,"creatable_since":15,"parents":["decision","ask"]}'::jsonb where kind='supertag' and id='reading';
update graph_nodes set attributes='{"block_type":true,"content":"block+","render":"host","version":17,"position":7,"since":13,"creatable_since":18}'::jsonb where kind='supertag' and id='plan_role';
update graph_nodes set attributes='{"kind":"string","since":14,"creatable_since":18,"name":"ci_repo","store_name":"ci_repo","position":8}'::jsonb where kind='attribute' and id='check/ci_repo';

insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,legacy_source_seq,asserted)
values
('supertag','callout','version','value','17',now(),'{"kind":"system","id":"block-schema-check-ci-target-create"}'::jsonb,0,null,true),
('supertag','ask','version','value','17',now(),'{"kind":"system","id":"block-schema-check-ci-target-create"}'::jsonb,0,null,true),
('supertag','requirement','version','value','17',now(),'{"kind":"system","id":"block-schema-check-ci-target-create"}'::jsonb,0,null,true),
('supertag','plan_task','version','value','17',now(),'{"kind":"system","id":"block-schema-check-ci-target-create"}'::jsonb,0,null,true),
('supertag','check','version','value','17',now(),'{"kind":"system","id":"block-schema-check-ci-target-create"}'::jsonb,0,null,true),
('supertag','decision','version','value','17',now(),'{"kind":"system","id":"block-schema-check-ci-target-create"}'::jsonb,0,null,true),
('supertag','reading','version','value','17',now(),'{"kind":"system","id":"block-schema-check-ci-target-create"}'::jsonb,0,null,true),
('supertag','plan_role','version','value','17',now(),'{"kind":"system","id":"block-schema-check-ci-target-create"}'::jsonb,0,null,true),
('supertag','plan_role','creatable_since','value','18',now(),'{"kind":"system","id":"block-schema-check-ci-target-create"}'::jsonb,0,null,true),
('attribute','check/ci_repo','creatable_since','value','18',now(),'{"kind":"system","id":"block-schema-check-ci-target-create"}'::jsonb,0,null,true);
