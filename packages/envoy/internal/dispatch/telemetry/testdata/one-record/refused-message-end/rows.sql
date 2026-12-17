SELECT session_id, stream_id, stream_seq, outcome, classes, first_refusal_at, last_refusal_at, JSONExtractString(dispatch_delivery, 'id')
FROM events.envoy_delivery_ends FINAL
WHERE session_id = 'ses_refuser'
