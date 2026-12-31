-- merge_bot_staging_left.cools: whether a landing gave the member up on a wait, or on a merge call
-- that GitHub refused with no conflict answer. mergebotstore.StagingMemberCooldowns then leaves the
-- member's head out of the next groups for the first cooldown, so the other members go on without it.
--
-- merge_bot_stagings.halted_at: when a merge of the landing gave another tree than the tested one. The
-- merge bot starts and lands nothing in the repository until a drained row newer than it stands in
-- merge_bot_merges (mergebot.LandStore.LandingHalt).
--
-- merge_bot_stagings.landing_wait: what the landing in flight waits for, or null: the reason, the pull
-- request where the wait is for one, and when the wait began (mergebot.LandingHold).
--
-- merge_bot_merges.refused_kind gets github_refused_unanswered: GitHub refused the merge call while it
-- gave no conflict answer for the pull request. Such a refusal ends no landing by itself.
--
-- Rollout: columns that are null or hold a constant default rewrite no row, and the release before this
-- one names its columns in every insert. It reads the new kind as text that stops no landing. The new
-- constraint permits each value that the old one did, so it is added not valid and reads no stored row.
-- The way back is an image rollback alone.
set local lock_timeout = '3s';
alter table public.merge_bot_staging_left add column cools boolean not null default false;
alter table public.merge_bot_stagings add column halted_at timestamptz, add column landing_wait jsonb;
alter table public.merge_bot_merges
    drop constraint merge_bot_merges_refused_kind_check,
    add constraint merge_bot_merges_refused_kind_check
        check (refused_kind in ('', 'github_refused', 'github_refused_unanswered', 'stack_merge_failed', 'merged_outside_landing')) not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (cools) on public.merge_bot_staging_left to dispatch_reader;
    grant select (halted_at, landing_wait) on public.merge_bot_stagings to dispatch_reader;
  end if;
end
$$;
