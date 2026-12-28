insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
values ('block', $1, 'mentions', $2, $3, now(), '{"kind":"user","id":"alice"}', 0, $4)
