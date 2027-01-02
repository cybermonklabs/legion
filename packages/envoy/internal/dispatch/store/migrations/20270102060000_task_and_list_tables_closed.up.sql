-- A request has no right on the tables of an issue's tasks, nor on those of the lists of issues, of closing an issue, of
-- the repositories' default branches and of the people of the graph. Each route that uses one runs with the tables' owner's
-- rights and asks itself what its reader sees. The change that has such a route run as the role of a request gives the table
-- a row rule first, or reads it for that route as the owner.
--
-- A request still writes issues, request keys, launches and attempts, whose triggers write or ask one of these tables. Those
-- triggers run as that owner, and only they call their functions.
alter function public.issues_issue_list_times() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.record_launch_team_lifecycle() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.refuse_reclaim_of_run_report_acceptance_key() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.refuse_reclaim_of_run_report_key() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function
  public.issues_issue_list_times(),
  public.record_launch_team_lifecycle(),
  public.refuse_reclaim_of_run_report_acceptance_key(),
  public.refuse_reclaim_of_run_report_key()
  from public;

revoke select, insert, update, delete on
  public.delivery_rank_order_wakes,
  public.issue_close_requests,
  public.issue_continuation_keys,
  public.issue_continuations,
  public.issue_list_times,
  public.person_node_hours,
  public.person_nodes,
  public.project_repository_ids,
  public.repository_default_branch_read_retries,
  public.repository_default_branches,
  public.workflow_launch_task_texts,
  public.workflow_merge_inclusions,
  public.workflow_people_waits,
  public.workflow_plan_cancellation_answers,
  public.workflow_review_checks_owed,
  public.workflow_run_report_acceptances,
  public.workflow_run_report_refusals,
  public.workflow_task_attempt_inputs,
  public.workflow_task_attempt_keys,
  public.workflow_task_attempt_keys_fill,
  public.workflow_task_attempts,
  public.workflow_task_carried_heads,
  public.workflow_task_ci_failures,
  public.workflow_task_defects,
  public.workflow_task_failure_rounds,
  public.workflow_task_github_readiness_owed,
  public.workflow_task_import_continuations,
  public.workflow_task_imports,
  public.workflow_task_pending_ci_failures,
  public.workflow_task_pull_requests,
  public.workflow_task_readiness_base_tips,
  public.workflow_task_readiness_repositories,
  public.workflow_task_return_refusals,
  public.workflow_task_slots,
  public.workflow_task_take_requests,
  public.workflow_task_waits
  from dispatch_app;
