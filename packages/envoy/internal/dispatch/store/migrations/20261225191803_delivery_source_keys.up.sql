-- Delivery and CI records retain nullable pull-request target keys during expansion.
alter table public.ci_check_runs add column target_project_keys text[];
alter table public.ci_check_suites add column target_project_keys text[];
alter table public.ci_commit_statuses add column target_project_keys text[];
alter table public.ci_workflow_jobs add column target_project_keys text[];
alter table public.ci_workflow_runs add column target_project_keys text[];
alter table public.ci_merged_head_runs add column target_project_key text;
alter table public.delivery_changes add column target_project_key text;
alter table public.delivery_pull_requests add column target_project_key text;
alter table public.delivery_run_jobs add column target_project_key text;
alter table public.delivery_run_warnings add column target_project_key text;
alter table public.delivery_runs add column target_project_key text;
alter table public.deploys add column target_project_key text;

alter view public.ci_repair_needs set (security_invoker = true);
alter view public.ci_receipt_uncovered set (security_invoker = true);
alter view public.pull_request_serving_window_checks set (security_invoker = true);

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (target_project_keys) on public.ci_check_runs to dispatch_reader;
        grant select (target_project_keys) on public.ci_check_suites to dispatch_reader;
        grant select (target_project_keys) on public.ci_commit_statuses to dispatch_reader;
        grant select (target_project_keys) on public.ci_workflow_jobs to dispatch_reader;
        grant select (target_project_keys) on public.ci_workflow_runs to dispatch_reader;
        grant select (target_project_key) on public.ci_merged_head_runs to dispatch_reader;
        grant select (target_project_key) on public.delivery_changes to dispatch_reader;
        grant select (target_project_key) on public.delivery_pull_requests to dispatch_reader;
        grant select (target_project_key) on public.delivery_run_jobs to dispatch_reader;
        grant select (target_project_key) on public.delivery_run_warnings to dispatch_reader;
        grant select (target_project_key) on public.delivery_runs to dispatch_reader;
        grant select (target_project_key) on public.deploys to dispatch_reader;
    end if;
end
$$;
