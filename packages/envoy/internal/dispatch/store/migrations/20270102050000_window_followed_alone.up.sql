set local lock_timeout = '3s';
lock table public.merge_window_repositories in access exclusive mode;

do $$
begin
  if exists (
    select from public.merge_window_repositories w
    left join public.repository_default_branches b using (repo)
    where b.repo is null or (w.followed_branch, w.followed_commit) is distinct from (w.default_branch, w.base_sha)
  ) then
    raise exception 'the branch or the commit that the merge window followed differs between its two names';
  end if;
end
$$;

drop trigger check_states_owe_older_gates on public.merge_window_repositories;
drop trigger merge_window_followed_pair on public.merge_window_repositories;
drop trigger repository_base_from_window on public.merge_window_repositories;
-- No release after <the release that gave the two columns new names> names them, and no build that can come back does.
-- squawk-ignore ban-drop-column
alter table public.merge_window_repositories drop column default_branch, drop column base_sha;
-- Only the two triggers above and the move of the two facts called these functions.
-- squawk-ignore ban-drop-function
drop function public.merge_window_followed_pair();
-- squawk-ignore ban-drop-function
drop function public.repository_base_from_window();
-- squawk-ignore ban-drop-function
drop function public.workflow_task_readiness_base_tip(text, text, timestamptz, text, text, timestamptz);
