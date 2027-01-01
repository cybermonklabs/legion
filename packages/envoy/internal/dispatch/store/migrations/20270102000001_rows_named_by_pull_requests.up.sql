-- Each table holds less than 16 MB in production, so these builds hold up their writers for a moment only. A concurrent
-- build waits for every older transaction of the database.
set local lock_timeout = '500ms';
-- The merge window reads the groups of a repository that still wait, and the ended ones stay in the table.
-- squawk-ignore require-concurrent-index-creation
create index merge_window_merge_groups_open
    on public.merge_window_merge_groups (repo, head_sha)
    where destroyed_at is null;
-- A changed pull request must find its rows of merge_window_merge_groups without reading the rest.
-- squawk-ignore require-concurrent-index-creation
create index merge_window_merge_groups_base
    on public.merge_window_merge_groups (base_sha);
-- A changed pull request must find its rows of merge_bot_stagings without reading the rest.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_commits
    on public.merge_bot_stagings using gin (commits jsonb_path_ops);
