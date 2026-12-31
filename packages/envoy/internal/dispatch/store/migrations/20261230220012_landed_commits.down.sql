set local lock_timeout = '500ms';
lock table "public"."branch_commits",
  "public"."ci_workflow_runs",
  "public"."delivery_runs",
  "public"."landed_commits",
  "public"."merge_window_repositories",
  "public"."repository_default_branches"
  in access exclusive mode nowait;
drop trigger repository_default_branches_landed on public.repository_default_branches;
drop trigger merge_window_repositories_landed on public.merge_window_repositories;
drop trigger delivery_runs_landed on public.delivery_runs;
drop trigger ci_workflow_runs_landed on public.ci_workflow_runs;
drop trigger branch_commits_landed on public.branch_commits;
drop trigger branch_commits_default on public.branch_commits;
drop function public.settle_landed_commit(text, text);
drop function public.repository_default_branches_landed();
drop function public.merge_window_repositories_landed();
drop function public.delivery_runs_landed();
drop function public.ci_workflow_runs_landed();
drop function public.branch_commits_landed();
drop function public.branch_commits_default();
drop table public.landed_commits;
drop function public.landed_commits_notify();
delete from public.schema_migrations where version = 20261230220012;
