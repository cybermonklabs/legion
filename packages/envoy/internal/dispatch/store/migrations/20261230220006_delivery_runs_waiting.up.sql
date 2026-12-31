-- The table holds less than 16 MB in production, so this build holds up its writers for a moment only. A concurrent
-- build waits for every older transaction of the database.
set local lock_timeout = '500ms';
-- A changed pull request must find its rows of delivery_runs without reading the rest.
-- squawk-ignore require-concurrent-index-creation
create index delivery_runs_waiting
    on public.delivery_runs (lower(repo), head_branch)
    where words_unread;
