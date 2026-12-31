-- The table holds less than 16 MB in production, so this build holds up its writers for a moment only. A concurrent
-- build waits for every older transaction of the database.
set local lock_timeout = '500ms';
-- A window reads the runs created in it. delivery_runs_kind_created holds the same times by COALESCE, which a policy
-- keeps out of a request's search.
-- squawk-ignore require-concurrent-index-creation
create index delivery_runs_kind_created_or_started
    on public.delivery_runs (repo, kind, (case when created_at is not null then created_at else started_at end));
-- A changed pull request must find its rows of delivery_runs without reading the rest.
-- squawk-ignore require-concurrent-index-creation
create index delivery_runs_head
    on public.delivery_runs (head_sha);
-- squawk-ignore require-concurrent-index-creation
create index delivery_runs_pull_request
    on public.delivery_runs (pr_number);
-- squawk-ignore require-concurrent-index-creation
create index delivery_runs_run
    on public.delivery_runs (run_id);
