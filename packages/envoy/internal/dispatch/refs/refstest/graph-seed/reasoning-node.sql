insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
values ($1, $2, $3, 'project', $4, now(), '{"kind":"user","id":"alice"}', 0)
