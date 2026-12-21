SELECT message_id, tupleElement(h, 'hold_id') AS hold_id, tupleElement(h, 'scope_kind'), tupleElement(h, 'scope_id'), tupleElement(h, 'stops'),
    tupleElement(h, 'stops_name'), tupleElement(h, 'started_at'), tupleElement(h, 'until'), tupleElement(h, 'cause'), tupleElement(h, 'detail')
FROM events.github_rate FINAL
ARRAY JOIN holds_set AS h
ORDER BY hold_id
