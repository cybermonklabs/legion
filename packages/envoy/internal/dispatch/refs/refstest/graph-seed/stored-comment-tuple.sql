insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
values ('comment', $1, $2, 'artifact', $3, now(), '{"kind":"user","id":"alice"}', 0, $4)
