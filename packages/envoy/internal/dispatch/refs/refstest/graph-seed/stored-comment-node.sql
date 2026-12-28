insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
values ('comment', $1, 'comment', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)
