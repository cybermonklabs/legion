insert into graph_nodes (kind, id, supertag, visibility, state, project_key, made_at, made_by, source_event)
values ($1, $2, $1, 'project', 'live', $3, now(), '{"kind":"user","id":"alice"}', 0)
on conflict (kind, id) do update set project_key = excluded.project_key
