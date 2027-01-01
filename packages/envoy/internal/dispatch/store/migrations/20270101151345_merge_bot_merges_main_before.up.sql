-- The table held less than 16 MB in production on 27 December (20261227134608), so this build holds up its writers
-- for a moment only. A concurrent build waits for every older transaction of the database.
set local lock_timeout = '500ms';
-- A group of the merge bot must find whether its base is the commit main held before one of the bot's merges without
-- reading the rest of the repository's merges.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_merges_main_before
    on public.merge_bot_merges (repo, main_before);
