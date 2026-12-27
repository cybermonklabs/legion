-- pgmigrate:non-transactional
-- The log holds millions of events, and few of them copy a row about a GitHub repository.
create index concurrently if not exists events_merge_bot_group
    on public.events ((payload ->> 'group'))
    where type = 'merge_bot.group_recorded';
