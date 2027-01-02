-- A change of the repositories of the merge window owes no check any more: pull_request_head_in_repo no longer reads them.
set local lock_timeout = '1s';
lock table public.merge_window_repositories in access exclusive mode;
drop trigger check_scope_owe_window_repository on public.merge_window_repositories;
-- squawk-ignore ban-drop-function
drop function public.check_scope_owe_window_repository();
-- squawk-ignore ban-drop-function
drop function public.check_scope_owe_repo_window(text);
