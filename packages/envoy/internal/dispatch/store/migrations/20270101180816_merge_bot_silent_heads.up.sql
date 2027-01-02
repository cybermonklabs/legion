-- 20270101180816_merge_bot_silent_heads.up.sql
--
-- merge_bot_silent_heads: one row for each pull request head that left a landing because GitHub gave
-- no answer for one of its facts for 10 minutes (mergebot.LandingWaitLimit) while it answered for the
-- other members. fact is the fact that had no answer (mergebot.LeftOutFactPullRequest,
-- LeftOutFactChangedFiles or LeftOutFactLayerBase), reason the landing's words for the wait, and since
-- when the landing wrote the row. The merge bot's group choice leaves such a head out
-- (mergebot.LeftOutGitHubSilent), and the window takes it as a head the bot does not take. Before
-- each group the bot asks GitHub once for that fact, and deletes the row where GitHub answers, or
-- where the pull request has another head or is no longer open. Any row can go at any time: the head
-- then comes back into the next group, and a landing that GitHub still does not answer for it waits
-- for it once more.
--
-- The release before this one neither reads nor writes the table, so it serves beside this one while
-- the release rolls (internal/dispatch/store/README.md, "Rolling releases"). The way back is an image
-- rollback, or the .down.sql file. No request reads or writes the table: its policy for dispatch_app
-- is false, and dispatch_app holds no right on it. The read role (dispatch_reader) reads the columns,
-- which hold no credential.
create table merge_bot_silent_heads (
    repo text not null,
    -- Pull-request numbers already use integer in pull_request_heads.number.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head text not null,
    fact text not null,
    reason text not null,
    since timestamptz not null default clock_timestamp(),
    primary key (repo, number, head)
);
alter table only public.merge_bot_silent_heads enable row level security;
create policy dispatch_row_security on public.merge_bot_silent_heads to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.merge_bot_silent_heads using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on public.merge_bot_silent_heads from dispatch_app;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (repo, number, head, fact, reason, since) on public.merge_bot_silent_heads to dispatch_reader;
  end if;
end
$$;
