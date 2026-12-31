-- The way back of 20261229064000_graph_supertags_linked_images.up.sql: the block types return to schema 25,
-- each with a later tuple. The creations that the up file's first text moved to 27 stay there, where
-- a build of 25 may not write them either. The store is append-only, so it deletes no node and no
-- tuple. It keeps the version row: to have a later boot apply the up file again, delete version
-- 20261229064000 from schema_migrations in the same transaction.

update graph_nodes
set attributes = jsonb_set(attributes, '{version}', '25'::jsonb)
where kind = 'supertag' and attributes->>'block_type' = 'true'
  and id in ('callout', 'ask', 'requirement', 'plan_task', 'check', 'decision', 'reading', 'plan_role', 'component', 'conclusion');

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag','callout','version','value','25',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','ask','version','value','25',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','requirement','version','value','25',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','plan_task','version','value','25',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','check','version','value','25',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','decision','version','value','25',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','reading','version','value','25',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','plan_role','version','value','25',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','component','version','value','25',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','conclusion','version','value','25',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true);
