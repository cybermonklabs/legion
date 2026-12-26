-- Repository records keep their repository's owner project or the deployment owner.
-- Link targets are nullable until the committed key fill reaches the stored rows.
alter table public.branch_commits add column project_key text, add column owner text, add column parties text[];
alter table public.ci_check_map_heads add column project_key text, add column owner text, add column parties text[];
alter table public.ci_check_maps add column project_key text, add column owner text, add column parties text[];
alter table public.ci_check_runs add column project_key text, add column owner text, add column parties text[], add column target_project_keys text[];
alter table public.ci_check_suites add column project_key text, add column owner text, add column parties text[], add column target_project_keys text[];
alter table public.ci_commit_statuses add column project_key text, add column owner text, add column parties text[], add column target_project_keys text[];
alter table public.ci_workflow_jobs add column project_key text, add column owner text, add column parties text[], add column target_project_keys text[];
alter table public.ci_workflow_runs add column project_key text, add column owner text, add column parties text[], add column target_project_keys text[];
alter table public.ci_merged_head_runs add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.commit_holds add column project_key text, add column owner text, add column parties text[];
alter table public.commit_pull_reads add column project_key text, add column owner text, add column parties text[];
alter table public.delivery_changes add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.delivery_pull_requests add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.delivery_run_jobs add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.delivery_run_warnings add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.delivery_runs add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.delivery_session_group_members add column project_key text, add column owner text, add column parties text[];
alter table public.deploys add column project_key text, add column owner text, add column parties text[], add column target_project_key text;

alter view public.ci_repair_needs set (security_invoker = true);
alter view public.ci_receipt_uncovered set (security_invoker = true);
alter view public.pull_request_serving_window_checks set (security_invoker = true);
