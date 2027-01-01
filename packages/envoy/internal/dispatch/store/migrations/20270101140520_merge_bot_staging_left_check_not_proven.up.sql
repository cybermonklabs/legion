-- pgmigrate:non-transactional
-- Serves the check_not_proven branch of mergebotstore.Store.ExcludedHeads, the failed-head lookup:
-- a member whose issue lists a check that its staging run did not prove leaves its landing alone
-- (mergebot.LeftCheckNotProven), and later groups leave its head out until the head changes.
-- Without it, that read passes over the whole departure history.
create index concurrently if not exists merge_bot_staging_left_check_not_proven on public.merge_bot_staging_left (repo, number, head)
    where reason = 'check_not_proven';
