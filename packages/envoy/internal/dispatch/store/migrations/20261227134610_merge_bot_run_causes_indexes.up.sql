-- The table holds less than 16 MB in production, so this build holds up its writers for a moment only. A concurrent
-- build waits for every older transaction of the database.
set local lock_timeout = '500ms';
-- A changed pull request must find its rows of merge_bot_run_causes without reading the rest.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_run_causes_run
    on public.merge_bot_run_causes (run);
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_run_causes_group_sha
    on public.merge_bot_run_causes (group_sha);
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_run_causes_named
    on public.merge_bot_run_causes using gin (named);
