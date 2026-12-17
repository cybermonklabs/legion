-- The alert tables the event store's alert runner reads and records in
-- (packages/envoy/cmd/alert-runner): events.alert_rules, a rule's query, schedule, route and
-- sources, and events.alert_state, each rule's item with the firing the runner last sent and the
-- listener's answer to it.
--
-- Both tables exist in a deployment that ran theorem-labs/agent-infra's events_0001_bus.sql, in
-- the four and six columns that file makes, so this migration creates each only where it is
-- absent, in exactly that shape, and then adds the runner's columns to it with ALTER TABLE ... ADD
-- COLUMN IF NOT EXISTS. A deployment with the older tables and one with an empty events database
-- therefore come out with the same columns, the same engine and the same key
-- (TestTheAlertTablesComeOutTheSameFromAnEmptyStoreAndFromTheOlderShape).
--
-- The store keeps one row for each (rule, item_key): ReplacingMergeTree(last_at) replaces an
-- item's row with its latest write. Each write of a row is later than the one before it, so a
-- read that orders by last_at reads the runner's latest word on an item before any merge.

CREATE TABLE IF NOT EXISTS events.alert_rules (
    name String,
    query String,
    schedule String,
    route String DEFAULT 'tree-architect'
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY name;

-- owner is the rule set a rule belongs to, and every rule's name begins with it and a dot;
-- version is the owner's rule set's version, and the runner runs each owner's newest; sources are
-- the keys of what the rule's query reads, which a rule names and the runner refuses it without.
ALTER TABLE events.alert_rules ADD COLUMN IF NOT EXISTS owner LowCardinality(String);

ALTER TABLE events.alert_rules ADD COLUMN IF NOT EXISTS version UInt32;

ALTER TABLE events.alert_rules ADD COLUMN IF NOT EXISTS sources Array(String);

CREATE TABLE IF NOT EXISTS events.alert_state (
    rule String,
    item_key String,
    first_at DateTime64(3, 'UTC'),
    last_at DateTime64(3, 'UTC'),
    sent UInt8,
    answer String
) ENGINE = ReplicatedReplacingMergeTree(last_at)
ORDER BY (rule, item_key);

-- firing numbers the item's appearances, and again marks the second message of one appearance,
-- the one the repeat interval after the first; tries counts the sends of that firing, recipient
-- and holder name the role it went to and the session the listener stored it for, reason carries
-- what a send the listener did not deliver answered, and cleared_at is when a run of the rule
-- first did not return the item again.
ALTER TABLE events.alert_state ADD COLUMN IF NOT EXISTS firing UInt32;

ALTER TABLE events.alert_state ADD COLUMN IF NOT EXISTS again UInt8;

ALTER TABLE events.alert_state ADD COLUMN IF NOT EXISTS tries UInt32;

ALTER TABLE events.alert_state ADD COLUMN IF NOT EXISTS recipient String;

ALTER TABLE events.alert_state ADD COLUMN IF NOT EXISTS holder String;

ALTER TABLE events.alert_state ADD COLUMN IF NOT EXISTS reason String;

ALTER TABLE events.alert_state ADD COLUMN IF NOT EXISTS cleared_at DateTime64(3, 'UTC');

-- A grant is the server's own, not the Replicated database's, so each runs ON CLUSTER events, as
-- the store's first migration's access statements do.
GRANT ON CLUSTER events SELECT ON events.alert_rules TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.alert_state TO legion_reader, legion_dispatch_reader;
