-- The table holds less than 16 MB in production, so this build holds up its writers for a moment only. A concurrent
-- build waits for every older transaction of the database.
set local lock_timeout = '500ms';
-- A changed pull request must find its rows of commit_holds without reading the rest.
-- squawk-ignore require-concurrent-index-creation
create index commit_holds_commit
    on public.commit_holds (commit_sha);
-- squawk-ignore require-concurrent-index-creation
create index commit_holds_merge
    on public.commit_holds (merge_sha);
