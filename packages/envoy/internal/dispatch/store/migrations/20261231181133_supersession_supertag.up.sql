-- 20261231181133_supersession_supertag.up.sql: the type of the mark that supersedes a branch of an issue's conversation.
-- The store refuses a node of a type it holds no supertag of, so this file adds the supertag with its two base attributes,
-- as the lens catalogue does for lens_kind. The type has no attribute node: what a mark holds is its tuples.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('supertag', 'supersession', 'supertag', 'project', 'live', '{}', '2026-12-31 18:11:33+00', '{"id": "supersession-supertag", "kind": "system"}', 0);

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values
  ('supertag', 'supersession', 'state', 'value', 'live', '2026-12-31 18:11:33+00', '{"id": "supersession-supertag", "kind": "system"}', 0, null, true),
  ('supertag', 'supersession', 'visibility', 'value', 'project', '2026-12-31 18:11:33+00', '{"id": "supersession-supertag", "kind": "system"}', 0, null, true);
