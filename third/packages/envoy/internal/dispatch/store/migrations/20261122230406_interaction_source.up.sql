-- replaces: 20261122230406_interaction_source.up.sql sha256:ccb3ab5af3ddbd414af7a146801339acddb64aaf4f96749879c8f9533c834a35
-- replaces: 20261122230406_interaction_source.up.sql sha256:7e9bd39e895c43ac03e5426ec5d08fc43b067f3e0fbc1e0cb1cd2c7384503e96
-- replaces: 20261122230406_interaction_source.up.sql sha256:b7eb40291ee79eced1cb1edfbbb799dd55979e508e3ff3f772ba99fffb45777a
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values
  ('attribute', 'interaction/source', 'attribute', 'project', 'live', '{"kind": "string", "name": "source", "position": 3, "store_name": "source"}', '2026-11-22 23:04:06+00', '{"id": "interaction-source", "kind": "system"}', 0);

-- The facts it carries, the tuples its row is the projection of, as 20261123174710 writes an
-- attribute node's: its two base attributes, each value its attributes column holds (a string as
-- itself, the position as its JSON text), and the attribute_of tuple that ties it to its type.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values
  ('attribute', 'interaction/source', 'attribute_of', 'supertag', 'interaction', '2026-11-22 23:04:06+00', '{"id": "interaction-source", "kind": "system"}', 0, null, true),
  ('attribute', 'interaction/source', 'kind', 'value', 'string', '2026-11-22 23:04:06+00', '{"id": "interaction-source", "kind": "system"}', 0, null, true),
  ('attribute', 'interaction/source', 'name', 'value', 'source', '2026-11-22 23:04:06+00', '{"id": "interaction-source", "kind": "system"}', 0, null, true),
  ('attribute', 'interaction/source', 'position', 'value', '3', '2026-11-22 23:04:06+00', '{"id": "interaction-source", "kind": "system"}', 0, null, true),
  ('attribute', 'interaction/source', 'state', 'value', 'live', '2026-11-22 23:04:06+00', '{"id": "interaction-source", "kind": "system"}', 0, null, true),
  ('attribute', 'interaction/source', 'store_name', 'value', 'source', '2026-11-22 23:04:06+00', '{"id": "interaction-source", "kind": "system"}', 0, null, true),
  ('attribute', 'interaction/source', 'visibility', 'value', 'project', '2026-11-22 23:04:06+00', '{"id": "interaction-source", "kind": "system"}', 0, null, true);
