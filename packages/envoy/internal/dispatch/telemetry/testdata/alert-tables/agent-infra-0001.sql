-- events.alert_rules and events.alert_state as theorem-labs/agent-infra's
-- transcript-store-infra/events_0001_bus.sql makes them, copied from that file at the commit the
-- transcript store runs. The deployment that ran it holds the tables in this shape, and Legion's
-- migration must come out at the same columns, engine and key over it as over an empty events
-- database (TestTheAlertTablesComeOutTheSameFromAnEmptyStoreAndFromTheOlderShape).

CREATE TABLE IF NOT EXISTS events.alert_rules (
    name String,
    query String,
    schedule String,
    route String DEFAULT 'tree-architect'
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY name;

CREATE TABLE IF NOT EXISTS events.alert_state (
    rule String,
    item_key String,
    first_at DateTime64(3, 'UTC'),
    last_at DateTime64(3, 'UTC'),
    sent UInt8,
    answer String
) ENGINE = ReplicatedReplacingMergeTree(last_at)
ORDER BY (rule, item_key);
