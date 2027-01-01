-- 20270101172517_merge_bot_staging_reruns.up.sql
--
-- R5 for a group that GitHub tests (spec v190): before the bot judges a push whose listed checks
-- failed, it runs once more the failed jobs of each Actions run behind a failed check, at the same
-- staging commit. merge_bot_staging_reruns holds one row for each such run of a push, written before
-- the bot asks GitHub: attempt is the attempt behind the failed check, and commit_sha the staging
-- commit. requested_at is when GitHub took the bot's rerun, null where the bot did not ask because
-- GitHub already held a newer attempt (advanced). rerun_attempt is the newer attempt that the bot
-- read, and completed_at and conclusion are when the bot read that attempt's end and how it ended.
-- flaky_written_at is when main's failure document took the tests that failed at attempt and passed
-- at rerun_attempt. A push's attempt in the staging reads comes from these rows.
--
-- The rows of a push are fixed by the staging and the push number, so no foreign key ties them to
-- merge_bot_staging_pushes, and the file takes no lock on a table that exists.
--
-- The release before this one neither reads nor writes the table: it judges a failed push at once,
-- as this one does while DISPATCH_MERGE_BOT_SECOND_RUN is off, so it serves beside this one while
-- the release rolls (internal/dispatch/store/README.md, "Rolling releases"). A pod of that release
-- that reads a staging with a pending rerun sees a push whose run failed, and judges it. The read
-- role (dispatch_reader) reads the columns, which hold no credential.
create table merge_bot_staging_reruns (
    repo text not null,
    staging uuid not null,
    n bigint not null,
    run bigint not null,
    attempt bigint not null,
    commit_sha text not null,
    intended_at timestamptz not null default now(),
    requested_at timestamptz,
    rerun_attempt bigint,
    advanced boolean not null default false,
    completed_at timestamptz,
    conclusion text,
    flaky_written_at timestamptz,
    primary key (repo, staging, n, run)
);
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (repo, staging, n, run, attempt, commit_sha, intended_at, requested_at, rerun_attempt, advanced, completed_at,
      conclusion, flaky_written_at) on public.merge_bot_staging_reruns to dispatch_reader;
  end if;
end
$$;
