insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
values ('lens', $1, 'has_kind', 'lens_kind', 'pre-mortem', now(), '{"kind":"user","id":"alice"}', 0)
