-- Find the newest authoritative ending for tested-content deduplication, without
-- allowing an operational abort or held outcome to suppress ready work.
-- mergebotstore.Store.LastAuthoritativeStaging and Store.StartStaging read this
-- terminal-verdict order. Store.EndStaging writes the verdict and ended_at fields
-- that admit an ending to this index.
-- Rollout: add an index only, with no row or column change. Apply before stage
-- activation. Production stays off/print until cutover approval.
-- This release creates the staging table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_authority on merge_bot_stagings (repo,ended_at desc,id desc)
where ended_at is not null and verdict in ('passed','lands','leaves','splits','conflict');
