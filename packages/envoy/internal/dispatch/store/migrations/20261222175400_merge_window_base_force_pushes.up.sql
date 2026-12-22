-- Rewriting or replacing a base branch can change a pull request's merge base without
-- changing its head. Keep its last invalidation separate so an in-flight list cannot erase it.
-- GitHub's time orders moves; the database timestamps invalidation on the same clock the
-- file reads use. Older builds ignore this new table during a roll.
create table merge_window_base_force_pushes (
    repo text not null,
    base_ref text not null,
    pushed_at timestamptz not null,
    invalidated_at timestamptz not null,
    uncertain boolean not null default false,
    bootstrap_at timestamptz,
    primary key (repo, base_ref)
);

-- The catch-up fences existing reads, but it is not a GitHub push and cannot order one.
insert into merge_window_base_force_pushes (repo, base_ref, pushed_at, invalidated_at, bootstrap_at)
    select distinct repo, base_ref, '-infinity'::timestamptz, now(), now() from pull_request_window_files;

-- Approval refreshes and scheduled passes must spend the same recovery allowance across replicas.
create table merge_window_file_bootstrap_budget (
    singleton boolean primary key check (singleton),
    used integer not null,
    last_admitted_at timestamptz not null
);

-- Use one freshness rule for approval refreshes, regular passes and evaluation.
create view merge_window_current_file_lists as
    select f.repo, f.number, f.head_sha, f.base_ref, f.files, f.unread
    from pull_request_window_files f
    left join merge_window_base_force_pushes p on p.repo = f.repo and p.base_ref = f.base_ref
    where p.invalidated_at is null or f.read_at > p.invalidated_at;
