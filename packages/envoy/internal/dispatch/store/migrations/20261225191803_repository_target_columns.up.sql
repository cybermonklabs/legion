-- Each row about a repository stores the projects that its pull requests claim, and the protection that it copied from
-- them. The columns are nullable and have no default: an earlier build writes these tables without them.
lock table only public.ci_check_runs,
  only public.ci_check_suites,
  only public.ci_commit_statuses,
  only public.ci_merged_head_runs,
  only public.ci_workflow_jobs,
  only public.ci_workflow_runs,
  only public.delivery_changes,
  only public.delivery_pull_requests,
  only public.delivery_run_jobs,
  only public.delivery_run_warnings,
  only public.delivery_runs,
  only public.deploys,
  only public.pull_request_attribution_moves,
  only public.pull_request_former_heads,
  only public.pull_request_link_reads,
  only public.pull_request_reads_owed,
  only public.pull_request_reviews
in access exclusive mode nowait;
alter table public.ci_check_runs
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.ci_check_suites
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.ci_commit_statuses
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.ci_merged_head_runs
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.ci_workflow_jobs
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.ci_workflow_runs
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.delivery_changes
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.delivery_pull_requests
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.delivery_run_jobs
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.delivery_run_warnings
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.delivery_runs
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.deploys
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.pull_request_attribution_moves
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.pull_request_former_heads
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.pull_request_link_reads
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.pull_request_reads_owed
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table public.pull_request_reviews
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.ci_check_runs to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.ci_check_suites to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.ci_commit_statuses to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.ci_merged_head_runs to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.ci_workflow_jobs to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.ci_workflow_runs to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.delivery_changes to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.delivery_pull_requests to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.delivery_run_jobs to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.delivery_run_warnings to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.delivery_runs to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.deploys to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_attribution_moves to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_former_heads to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_link_reads to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_reads_owed to dispatch_reader;
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_reviews to dispatch_reader;
  end if;
end
$$;
