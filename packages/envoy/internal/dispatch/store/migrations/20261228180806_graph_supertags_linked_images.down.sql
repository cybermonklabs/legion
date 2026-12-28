-- The way back of 20261228180806_graph_supertags_linked_images.up.sql: the block types return to schema 23 and
-- the creations it staged at 25 return to 24, each with a later tuple. The store is append-only, so
-- it deletes no node and no tuple. It keeps the version row: to have a later boot apply the up file
-- again, delete version 20261228180806 from schema_migrations in the same transaction.

update graph_nodes
set attributes = jsonb_set(attributes, '{creatable_since}', '24'::jsonb)
where (kind = 'supertag' and id in ('component', 'conclusion'))
   or (kind = 'attribute' and id in (
       'plan_task/pull_request', 'plan_task/attests', 'plan_task/workspace',
       'requirement/kind', 'requirement/under', 'requirement/supports', 'requirement/about',
       'requirement/base', 'requirement/removes',
       'check/statement', 'check/procedure', 'check/runner', 'check/selector', 'check/job',
       'check/time_limit', 'check/base', 'check/removes',
       'component/name', 'component/kind', 'component/under', 'component/joins',
       'component/base', 'component/removes',
       'conclusion/statement', 'conclusion/difference', 'conclusion/no_statement'));

update graph_nodes
set attributes = jsonb_set(attributes, '{issue_tree_creatable_since}', '24'::jsonb)
where kind = 'attribute' and id = 'plan_task/needs';

update graph_nodes
set attributes = jsonb_set(attributes, '{version}', '23'::jsonb)
where kind = 'supertag' and attributes->>'block_type' = 'true'
  and id in ('callout', 'ask', 'requirement', 'plan_task', 'check', 'decision', 'reading', 'plan_role', 'component', 'conclusion');

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag','component','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','conclusion','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','plan_task/pull_request','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','plan_task/attests','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','requirement/kind','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','requirement/under','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','requirement/supports','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','requirement/about','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','requirement/base','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','requirement/removes','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','check/statement','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','check/procedure','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','check/runner','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','check/selector','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','check/job','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','check/time_limit','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','check/base','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','check/removes','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','component/name','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','component/kind','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','component/under','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','component/joins','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','component/base','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','component/removes','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','conclusion/statement','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','conclusion/difference','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','conclusion/no_statement','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('attribute','plan_task/needs','issue_tree_creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','callout','version','value','23',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','ask','version','value','23',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','requirement','version','value','23',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','plan_task','version','value','23',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','check','version','value','23',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','decision','version','value','23',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','reading','version','value','23',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','plan_role','version','value','23',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','component','version','value','23',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true),
       ('supertag','conclusion','version','value','23',now(),'{"kind":"system","id":"block-schema-linked-images"}'::jsonb,0,null,true);
