-- 20261130064833_graph_supertags_spec_node.up.sql
--
-- Adds the supertag `spec_node`, the type of a node of the approved spec of a spec source of a
-- project (D3 of the work-units plan; internal/dispatch/specstore): one node per statement, check,
-- component and interface, addressed `<project>/<owner>/<repo>/<id>`, whose approved texts are
-- values appended to it. The supertag declares no block type, so it carries no version and no
-- attribute, as the seed writes such a supertag (20261109051232), and no block type moves.
--
-- A type is a node of the store, and only a migration writes one (cmd/dispatch's
-- requireNoRouteOrCommandWritesAType), so the supertag reaches a store as this migration, in the
-- release of the binary whose reader of the approved spec reads nodes of it, and before any writer
-- of the approved spec writes one.
--
-- It is written after the store's backfill, as the type migrations since 20261128205540 are, and
-- in the same shape: the migration census admits a write of graph_nodes or graph_tuples above its
-- table limit only as a bounded write, so this migration writes the node and its tuples as literal
-- rows, with no `on conflict`. It runs once, as the runner applies every file; a second run all the
-- same stops at its insert, on graph_nodes' primary key, and the runner's one transaction takes back
-- everything it wrote. The migration records no event, so its tuples carry the `source_event`
-- sentinel 0, and its rows carry a writer of their own.
--
-- The way back is the image alone: a build of the release before reads a supertag node it does
-- not name as a type with no block, which changes nothing it serves.

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('supertag', 'spec_node', 'supertag', 'project', 'live', '{}'::jsonb,
        now(), '{"kind": "system", "id": "supertag-spec-node"}'::jsonb, 0);

-- The node's two base attributes, as the tuples they are, as the seed states them: at the time and
-- by the writer of the node's row.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'spec_node', 'state', 'value', 'live', now(), '{"kind": "system", "id": "supertag-spec-node"}'::jsonb, 0, null, true),
       ('supertag', 'spec_node', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "supertag-spec-node"}'::jsonb, 0, null, true);
