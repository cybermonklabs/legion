-- pgmigrate:non-transactional
-- Earlier releases write empty drain IDs. The uniqueness rule applies only to named drains.
create unique index concurrently if not exists merge_bot_merges_drain_id
    on merge_bot_merges (repo, drain_id)
    where action = 'drained' and drain_id <> '';
