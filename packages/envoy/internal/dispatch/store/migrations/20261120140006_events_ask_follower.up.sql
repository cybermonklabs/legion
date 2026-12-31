-- pgmigrate:non-transactional
-- replaces: 20261120140006_events_ask_follower.up.sql sha256:ec7edb7ab63cbabe0e413fec0b88002b01ace5e343b912e9430cea304e2bcb96
-- replaces: 20261120140006_events_ask_follower.up.sql sha256:e0bd786a3f55582aeb217b45f02bdb1a6d508a42b0980023cae0a8c367ff042d
-- replaces: 20261120140006_events_ask_follower.up.sql sha256:67181a06c78e9a640cdfe5d45e6a8237510068c01caa26f0712366b97bad8121
-- 20261120140006_events_ask_follower.up.sql: the index on events through which a read at a cut
-- finds the follows and unfollows of each ask, built concurrently.
create index concurrently if not exists events_ask_follower
    on events ((payload->>'ask_id'), id) include (created_at)
    where type in ('ask.follower_added', 'ask.follower_removed');
