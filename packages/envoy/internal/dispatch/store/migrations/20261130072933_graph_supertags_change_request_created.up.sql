-- 20261130072933_graph_supertags_change_request_created.up.sql
--
-- The block schema moves from version 12 to version 13, so a build creates the fields of a change
-- request of The Spec that version 12 reads (20261130044849_graph_supertags_change_request):
-- `requirement`'s `kind`, `under`, `supports`, `about`, `base` and `removes`, `check`'s `statement`,
-- `procedure`, `runner`, `selector`, `job`, `time_limit`, `base` and `removes`, and the block types
-- `component` and `conclusion`. Each attribute node already says it is created from version 13, so
-- no attribute node changes: only the version of every block type moves, as each type migration
-- moves it, since the schema the store's nodes build takes the highest version of its block types.
--
-- A release of this migration must follow a deployed release of 20261130044849 (cmd/dispatch/README.md,
-- "Stored documents"): a rollback from this release meets a build that reads every field this one
-- creates.
--
-- It is written after the store's backfill, in 20261130044849's shape: each block type's supertag
-- node is set to its whole attributes, the literal 20261130044849 set on it with 13 in place of 12,
-- and the move is appended as the `version` value tuple it is. Nothing but a migration writes a type
-- node, and no migration after 20261130044849 writes one of the seven, so that is what each holds.
-- It runs once, records no event (`source_event` 0), and its rows carry a writer of their own. The
-- way back is the image alone: a build of version 12 installs a store schema of 13 at 12
-- (pmdoc.Install's asOfVersion) and answers a document holding a field it does not create as one it
-- reads.

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 13, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 13, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 5, "since": 12, "creatable_since": 13}'::jsonb
where kind = 'supertag' and id = 'component';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 6, "since": 12, "creatable_since": 13}'::jsonb
where kind = 'supertag' and id = 'conclusion';

-- The move, as the tuple it is: each block type's newest `version` tuple is the 13 its row now
-- carries, and the versions before it stay in its history.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values
  ('supertag', 'ask', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-change-request-created"}', 0, null, true),
  ('supertag', 'callout', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-change-request-created"}', 0, null, true),
  ('supertag', 'check', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-change-request-created"}', 0, null, true),
  ('supertag', 'component', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-change-request-created"}', 0, null, true),
  ('supertag', 'conclusion', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-change-request-created"}', 0, null, true),
  ('supertag', 'plan_task', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-change-request-created"}', 0, null, true),
  ('supertag', 'requirement', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-change-request-created"}', 0, null, true);
