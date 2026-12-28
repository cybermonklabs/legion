insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
values ('block', $1, 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)
