-- pgmigrate:non-transactional
create index concurrently if not exists merge_bot_stagings_member_prefixes
    on public.merge_bot_stagings using gin (public.merge_bot_member_keys(members))
    where sha is not null;
