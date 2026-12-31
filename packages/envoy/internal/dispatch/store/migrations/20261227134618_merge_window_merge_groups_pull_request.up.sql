-- The table holds less than 16 MB in production, so this build holds up its writers for a moment only. A concurrent
-- build waits for every older transaction of the database.
set local lock_timeout = '500ms';
-- A changed pull request must find its rows of merge_window_merge_groups without reading the rest.
-- squawk-ignore require-concurrent-index-creation
create index merge_window_merge_groups_pull_request
    on public.merge_window_merge_groups ((substring(head_ref from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-')));
