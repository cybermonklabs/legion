-- Find stale-stack exclusions by repository, pull request and head without
-- scanning departure history. mergebotstore.Store.ExcludedHeads reads this
-- predicate in its stale_stack branch. mergebot.Bot.stagingWorkerError calls
-- Store.EndStaging to record departures for that exact head.
-- Rollout: add an index to the bot-only departure table without changing stored
-- reasons or columns. Apply before stage activation and keep production off/print
-- until cutover approval.
-- This release creates the departure table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_staging_left_stale_stack on merge_bot_staging_left (repo,number,head)
where reason='stale_stack';
