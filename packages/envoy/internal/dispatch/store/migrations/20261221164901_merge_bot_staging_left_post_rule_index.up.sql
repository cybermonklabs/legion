-- pgmigrate:non-transactional
-- Restrict the exclusion lookup to departures the posting rule can record.
-- A concurrent build does not hold off the bot's ordinary writes.
create index concurrently if not exists merge_bot_staging_left_post_rule
    on merge_bot_staging_left (repo, number, head)
    where reason in ('group_check_failed', 'refused');
