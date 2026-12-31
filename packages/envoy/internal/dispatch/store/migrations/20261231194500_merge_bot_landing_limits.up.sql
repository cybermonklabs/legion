-- merge_bot_stagings.landing_wait: what the landing in flight waits for, or null: the reason, the pull
-- request where the wait is for one, and when the wait began (mergebot.LandingHold). The merge bot
-- writes it and the staging page shows it.
--
-- merge_bot_merges.untold_layers: the pull requests of this merge whose issues are owed a notice, which
-- mergebotstore.UntoldMerges reads: GitHub refused the merge for the first time in its staging, or the
-- merge gave the default branch another tree than the staging tested. A told notice leaves the array.
--
-- Rollout: columns that are null or hold a constant default rewrite no row, and the release before this
-- one names its columns in every insert. It reads neither column. The way back is an image rollback alone.
set local lock_timeout = '3s';
alter table public.merge_bot_stagings add column landing_wait jsonb;
alter table public.merge_bot_merges add column untold_layers integer[] not null default '{}'::integer[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (landing_wait) on public.merge_bot_stagings to dispatch_reader;
    grant select (untold_layers) on public.merge_bot_merges to dispatch_reader;
  end if;
end
$$;
