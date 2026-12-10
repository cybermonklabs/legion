-- Read math nodes at schema 16. Creation remains staged until schema 17.
-- The block schema moves from 15 to 16. Native node declarations come from the binary.
-- The store's supertag versions select the manifest version it installs.
-- Keep every previously staged element staged: raising this version must not enable
-- another feature's writer. The two still-staged elements, the type plan_role and the
-- attribute check/ci_repo, move from creatable_since 16 to 17 and keep their since.
-- decision, reading, decision's eight attributes and ask/shaped keep the
-- creatable_since 15 that 20261201193844_graph_supertags_version_15 left on them.
-- Updates address primary keys, and inserts contain literal rows.
-- It follows 20261201193844_graph_supertags_version_15 and writes on each node it
-- changes the whole attributes that migration left on it, but the values it moves.
-- On ask it follows 20261203111020_graph_supertags_ask_waits_on_person too, and keeps
-- the waits_on_person that migration added.
-- This migration is numbered below 20261203165018_question_map_revisions.
-- The runner applies every unrecorded version, so the question map may already be
-- applied when these type rows change. Its graph_tuples triggers run only for a
-- copied_from tuple to an ask. These inserts use version or creatable_since with
-- to_kind value, so none of those triggers runs for them.
-- Roll back the image alone; leave the store and its recorded migration intact.
update graph_nodes set attributes = '{"block_type":true,"content":"block+","render":"host","version":16,"position":0}'::jsonb where kind = 'supertag' and id = 'callout';
update graph_nodes set attributes = '{"block_type":true,"content":"paragraph+ bullet_list?","render":"host","version":16,"position":1,"waits_on_person":true}'::jsonb where kind = 'supertag' and id = 'ask';
update graph_nodes set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":16,"position":2,"since":3,"creatable_since":3}'::jsonb where kind = 'supertag' and id = 'requirement';
update graph_nodes set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":16,"position":3,"since":3,"creatable_since":3}'::jsonb where kind = 'supertag' and id = 'plan_task';
update graph_nodes set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":16,"position":4,"since":3,"creatable_since":3}'::jsonb where kind = 'supertag' and id = 'check';
update graph_nodes set attributes = '{"block_type":true,"content":"block+","render":"host","version":16,"position":5,"since":12,"creatable_since":15}'::jsonb where kind = 'supertag' and id = 'decision';
update graph_nodes set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":16,"position":6,"since":12,"creatable_since":15,"parents":["decision","ask"]}'::jsonb where kind = 'supertag' and id = 'reading';
update graph_nodes set attributes = '{"block_type":true,"content":"block+","render":"host","version":16,"position":7,"since":13,"creatable_since":17}'::jsonb where kind = 'supertag' and id = 'plan_role';

update graph_nodes set attributes = '{"kind":"string","since":14,"creatable_since":17,"name":"ci_repo","store_name":"ci_repo","position":8}'::jsonb where kind = 'attribute' and id = 'check/ci_repo';

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag','callout','version','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','ask','version','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','requirement','version','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','plan_task','version','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','check','version','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','decision','version','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','reading','version','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','plan_role','version','value','16',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('supertag','plan_role','creatable_since','value','17',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true),
('attribute','check/ci_repo','creatable_since','value','17',now(),'{"kind":"system","id":"block-schema-math"}'::jsonb,0,null,true);
