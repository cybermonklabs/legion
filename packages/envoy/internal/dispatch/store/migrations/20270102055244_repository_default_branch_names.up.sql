-- 20270102055244_repository_default_branch_names.up.sql
--
-- What GitHub's last repository read named besides the default branch, stored beside it
-- (INFRA-3663). It adds to repository_default_branches:
--   fork           whether GitHub named the repository a fork;
--   full_name      the name GitHub answered for the repository, which differs from repo after a
--                  rename;
--   named_at       the time of the read that named them; where it equals read_at, the branch and
--                  the names come from one read;
--   repository_id  GitHub's id of the repository, by which a GitHub authority event (a removal from
--                  the installation, a rename, a transfer, a deletion) names it;
--   observed_from  a time no later than the start of the read that named them, on the database's
--                  clock: the database's time after GitHub answered, less the time the read took as
--                  the process measured it. named_at is the process's clock, which can run ahead.
-- The hourly repository pass and a results read that asks GitHub write them after the branch, and
-- only where the row's read_at is that same read. A write that learns the default branch alone, such
-- as the merge window's or one of the release before this one, moves read_at and leaves them as they
-- are, so the row no longer pairs them.
--
-- repository_fact_clears holds, for each scope that a GitHub authority event or a change of a
-- repository's default branch names, when Dispatch last cleared what it stored of that scope: kind
-- 'every' with key '' for every repository, kind 'id' with GitHub's id in decimal, and kind 'name'
-- with the lower-case owner/name. The apply records a clear whether or not a row exists yet, and
-- clears fork and full_name of the matching rows, moving named_at to the clear time. A write of the
-- names refuses a read whose observed_from is at or before a clear it sees; a reader of the names
-- checks the clears again, since a clear can commit while a write runs.
--
-- Five nullable columns, added with no default and no check, and one new empty table: no row is
-- read or rewritten. The release before this one neither reads nor writes them, and its upsert
-- leaves the columns as they are, so it rolls beside this one (internal/dispatch/store/README.md,
-- "Rolling releases"). Locks: ACCESS EXCLUSIVE on repository_default_branches for the one ALTER,
-- which rewrites nothing. The read role reads the new columns and the new table, none of which
-- holds a credential.
set local lock_timeout = '3s';
alter table public.repository_default_branches
    add column fork boolean,
    add column full_name text,
    add column named_at timestamptz,
    add column repository_id bigint,
    add column observed_from timestamptz;

create table public.repository_fact_clears (
    kind text not null check (kind in ('every', 'id', 'name')),
    key text not null,
    cleared_at timestamptz not null,
    primary key (kind, key)
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_app') then
    grant select, insert, update on public.repository_fact_clears to dispatch_app;
  end if;
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (fork, full_name, named_at, repository_id, observed_from) on public.repository_default_branches to dispatch_reader;
    grant select (kind, key, cleared_at) on public.repository_fact_clears to dispatch_reader;
  end if;
end
$$;
