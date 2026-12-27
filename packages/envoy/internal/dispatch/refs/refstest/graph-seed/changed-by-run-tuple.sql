insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
values ($1, $2, 'changed_by_run', 'interaction', '22222222-2222-4222-8222-222222222222', now(), '{"kind":"user","id":"alice"}', 0)
