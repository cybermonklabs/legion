insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
values ($1, $2, 'authored_by', $3, $4, now(), '{"kind":"user","id":"alice"}', 0)
