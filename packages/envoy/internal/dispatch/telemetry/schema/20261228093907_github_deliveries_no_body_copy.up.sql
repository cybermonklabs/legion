-- The listener's body copy of a GitHub delivery, on its repository's body subject
-- notifications.github.<owner>.<repo>.body (contracts.GithubBodyKind), is the delivery's own
-- envelope under another subject, with the same dedupe key. events.github_deliveries keeps one row
-- for each delivery, but its view wrote one row for each message, and events.github_deliveries is a
-- ReplacingMergeTree that legion_reader's view reads without FINAL: until ClickHouse merged the two,
-- a delivery and its body copy read as two rows there and in events.bus_freshness, and a merge kept
-- whichever came last, the copy's subject among them. The view now leaves out the exact body
-- subject, five tokens ending in body; events.bus keeps the copy. A push to a tag or branch named
-- body, notifications.github.<owner>.<repo>.push.<tag|branch>.body, has more tokens and stays.
-- A row of a body copy written before this migration stays, and a merge may keep it in place of
-- its delivery's own row, which it repeats but for subject and written_at.
--
-- The statement can run again, as any MODIFY QUERY to the query a view has can.
ALTER TABLE events.github_deliveries_mv MODIFY QUERY
WITH
    JSONExtractString(body, 'payload') AS github,
    JSONExtractString(body, 'dedupe_key') = concat('github.', JSONExtractString(body, 'source_event_id')) AS is_delivery
SELECT
    if(is_delivery, JSONExtractString(body, 'dedupe_key'), concat('event.', JSONExtractString(body, 'event_id'))) AS fact_key,
    if(is_delivery, JSONExtractString(body, 'source_event_id'), '') AS delivery_id,
    JSONExtractString(body, 'event_id') AS event_id,
    lower(JSONExtractString(github, 'repo')) AS repository,
    JSONExtractString(github, 'kind') AS kind,
    JSONExtractString(github, 'action') AS action,
    toUInt64OrZero(trim(BOTH '"' FROM JSONExtractRaw(github, 'number'))) AS number,
    fromUnixTimestamp64Milli(JSONExtractInt(body, 'issued_at'), 'UTC') AS received_at,
    github AS payload,
    subject,
    '' AS project_key,
    written_at
FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS'
    AND startsWith(subject, 'notifications.github.')
    AND JSONExtractString(body, 'source') = 'github'
    AND (is_delivery OR JSONExtractString(body, 'event_id') != '')
    AND NOT (endsWith(subject, '.body') AND length(splitByChar('.', subject)) = 5);
