-- merge_bot_staging_pushes.named: the targets of a named-test run (mergebot.StagingPush.Named),
-- which tests only them at the staging's commit, as the second run of a failed group's failed
-- tests (R5) does. Null for a run of the full list.
-- merge_bot_staging_pushes.named_of: the push whose failed tests a second run runs once more, also a
-- second run of the full list (named null), and each push that repeats a second run. Null on any
-- other push.
-- Rollout: two nullable columns on a bot-only table. The release before this one names its
-- columns in every insert and reads neither, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases"). That release runs a named push as a
-- full run. When it starts the push's plan Job, this release takes no result of that plan, whose
-- plan Job's intent does not name the push's targets and commit: the push has no result, and its
-- named targets run again. When this release started the named plan, that release refuses the
-- plan, and the push it starts again names no targets; this release judges that full run as one
-- after the second run, with no third run.
-- The schema rolls beside the release before; second runs do not: keep
-- DISPATCH_MERGE_BOT_SECOND_RUN off while any pod runs that release, and follow the setting's
-- rollback steps before a return to it (docs/site/src/content/docs/dispatch/merge-bot.md).
set local lock_timeout = '3s';
alter table public.merge_bot_staging_pushes add column named text[], add column named_of bigint;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (named, named_of) on public.merge_bot_staging_pushes to dispatch_reader;
  end if;
end
$$;
