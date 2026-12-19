SELECT arrayElement(splitByChar('.', subject), -1) AS kind,
    JSONExtractString(body, 'source_event_id') AS id,
    JSONExtractString(JSONExtractString(body, 'payload'), 'kind') AS repaired,
    count() AS copies
FROM events.bus
WHERE stream = 'ENVOY_CI_EVENTS'
GROUP BY kind, id, repaired
ORDER BY id
