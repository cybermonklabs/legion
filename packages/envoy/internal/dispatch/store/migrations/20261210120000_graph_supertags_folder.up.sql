-- 20261210120000_graph_supertags_folder.up.sql
--
-- Adds the non-block `folder` supertag and its string `name` attribute to the node store,
-- modelled on 20261123174710_lens_catalogue.up.sql.
--
-- A folder is never a document block, so this migration sets no `block_type` and does not move
-- the block schema version. Each statement inserts literal `values` rows in ascending `(kind, id)`
-- order, nodes before tuples, so the pre-deploy migration census admits both as bounded writes on
-- `graph_nodes` and `graph_tuples` above the table size limit. Every row carries source_event 0
-- and the fixed timestamp '2026-12-10 12:00:00+00'.
--
-- Deploy a release containing migrations through 20261210003352_events_issue_session_writes
-- before this one. That baseline installs the question-map triggers of graph_nodes and
-- graph_tuples (20261203165024 and 20261203165025) and the later function changes, including
-- 20261209083726_primary_version_issue_lock_order. The census reads the catalog before pending
-- migrations apply, so it cannot admit this seed's bounded writes beside those pending changes.
-- Once they are installed, none of these tuples is copied_from to an ask, so the census proves
-- that graph_tuples' question-map triggers run for none of the seed's rows.

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values
  ('attribute', 'folder/name', 'attribute', 'project', 'live', '{"kind": "string", "name": "name", "position": 0, "store_name": "name"}', '2026-12-10 12:00:00+00', '{"id": "folder-schema", "kind": "system"}', 0),
  ('supertag', 'folder', 'supertag', 'project', 'live', '{}', '2026-12-10 12:00:00+00', '{"id": "folder-schema", "kind": "system"}', 0);

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values
  ('attribute', 'folder/name', 'attribute_of', 'supertag', 'folder', '2026-12-10 12:00:00+00', '{"id": "folder-schema", "kind": "system"}', 0, null, true),
  ('attribute', 'folder/name', 'kind', 'value', 'string', '2026-12-10 12:00:00+00', '{"id": "folder-schema", "kind": "system"}', 0, null, true),
  ('attribute', 'folder/name', 'name', 'value', 'name', '2026-12-10 12:00:00+00', '{"id": "folder-schema", "kind": "system"}', 0, null, true),
  ('attribute', 'folder/name', 'position', 'value', '0', '2026-12-10 12:00:00+00', '{"id": "folder-schema", "kind": "system"}', 0, null, true),
  ('attribute', 'folder/name', 'state', 'value', 'live', '2026-12-10 12:00:00+00', '{"id": "folder-schema", "kind": "system"}', 0, null, true),
  ('attribute', 'folder/name', 'store_name', 'value', 'name', '2026-12-10 12:00:00+00', '{"id": "folder-schema", "kind": "system"}', 0, null, true),
  ('attribute', 'folder/name', 'visibility', 'value', 'project', '2026-12-10 12:00:00+00', '{"id": "folder-schema", "kind": "system"}', 0, null, true),
  ('supertag', 'folder', 'state', 'value', 'live', '2026-12-10 12:00:00+00', '{"id": "folder-schema", "kind": "system"}', 0, null, true),
  ('supertag', 'folder', 'visibility', 'value', 'project', '2026-12-10 12:00:00+00', '{"id": "folder-schema", "kind": "system"}', 0, null, true);
