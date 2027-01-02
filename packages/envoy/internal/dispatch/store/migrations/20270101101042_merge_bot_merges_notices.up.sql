-- merge_bot_merges.notice_issues: the issue that each pull request of the merge claimed when the bot
-- intended the merge, keyed by its number; a pull request with no entry had no claim that Dispatch
-- read, and the notice then tells its staged claim. The landing's guard checks that claim just before
-- the intent, so a notice that the merge did not give the tested change tells the issue that the pull
-- request merged under (mergebotstore's intendMerge writes it, UntoldMerges reads it).
--
-- merge_bot_merges.refused_notices: the notices that could not be sent, keyed by the pull request's
-- number, each with the words of the refusal: GitHub refused the comment on a pull request for good,
-- or the merge bot has no GitHub client or repository name to send it with. Such a notice leaves
-- untold_layers, as a told one does.
--
-- Rollout: columns with a constant default rewrite no row, and the release before this one names its
-- columns in every insert. That release reads neither column. The catalog change holds
-- merge_bot_merges ACCESS EXCLUSIVE for its catalog write, and it locks no other table (README,
-- busy_tables.txt). The way back is an image rollback, or the .down.sql file.
set local lock_timeout = '3s';
alter table public.merge_bot_merges add column notice_issues jsonb not null default '{}'::jsonb,
  add column refused_notices jsonb not null default '{}'::jsonb;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (notice_issues, refused_notices) on public.merge_bot_merges to dispatch_reader;
  end if;
end
$$;
