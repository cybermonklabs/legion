insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
values ($1, $2, $1, 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)
