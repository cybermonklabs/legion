-- The way back of 20261224081814_graph_supertags_linked_images.up.sql: it leaves the block schema
-- a reader reads (pmdoc/schemanodes.Read) as 20261224021908_graph_supertags_change_request left
-- it, schema 23, where the change request's elements and plan_task's `pull_request`, `attests`,
-- `workspace` and issue-tree `needs` are created from 24. The store is append-only (graphstore's
-- TestNoMigrationDeletesANodeOrATuple), so it deletes no node and no tuple. It puts the creation
-- of every element the up file staged at 25 back at 24: the block types `component` and
-- `conclusion`, the twenty-six attributes the up file names and the issue-tree form of
-- plan_task/needs; and it moves the ten block types from 24 back to 23. Each change goes with the
-- tuple that states it, under the up file's writer, as the up file states its own.
--
-- It deletes no row of schema_migrations. An operator who rolls the store back runs this file and
-- then deletes version 20261224081814 from schema_migrations, in one transaction, so that a later
-- boot of a build that holds the up file applies it again. A build of 23 then installs the store's
-- schema as it did before the up file; it reads a document that holds a linked image, which a
-- build of 24 writes, as one that holds a plain image, and drops the link from what it writes.
--
-- Bounded writes only, on schema rows that no route or command writes: primary-key updates of
-- thirty-seven nodes and thirty-nine literal tuples.
-- TestTheLinkedImagesMigrationsWayBackLeavesTheSchemaTheChangeRequestMigrationLeft holds the
-- result.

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
