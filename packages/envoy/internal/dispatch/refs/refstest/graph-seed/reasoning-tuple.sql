insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
values ($1, $2, $3, $4, $5, now(), '{"kind":"user","id":"alice"}', 0, $6)
