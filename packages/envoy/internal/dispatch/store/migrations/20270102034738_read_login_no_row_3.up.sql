-- The read login may not read these tables while its rules are on.
set local lock_timeout = '500ms';
lock table public.search_upkeep_window_ages,
  public.search_word_counts,
  public.search_word_projects,
  public.session_history_complete,
  public.session_moves,
  public.session_projects,
  public.session_reached_projects,
  public.session_tuple_marks,
  public.task_run_starts_fill_unreadable,
  public.workflow_launch_task_texts,
  public.workflow_merge_inclusions,
  public.workflow_people_waits,
  public.workflow_plan_cancellation_answers,
  public.workflow_run_report_acceptances,
  public.workflow_run_report_refusals,
  public.workflow_step_fill,
  public.workflow_step_order,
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
  public.workflow_task_waits,
  public.writing_check_events
  in access exclusive mode nowait;
alter table only public.search_upkeep_window_ages enable row level security;
create policy dispatch_every_row on public.search_upkeep_window_ages using (true);
create policy dispatch_read_login on public.search_upkeep_window_ages as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_upkeep_window_ages', false) and (select public.dispatch_reads_table('search_upkeep_window_ages', false)));
alter table only public.search_word_counts enable row level security;
create policy dispatch_every_row on public.search_word_counts using (true);
create policy dispatch_read_login on public.search_word_counts as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_word_counts', false) and (select public.dispatch_reads_table('search_word_counts', false)));
alter table only public.search_word_projects enable row level security;
create policy dispatch_every_row on public.search_word_projects using (true);
create policy dispatch_read_login on public.search_word_projects as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_word_projects', false) and (select public.dispatch_reads_table('search_word_projects', false)));
create policy dispatch_read_login on public.session_history_complete as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('session_history_complete', false) and (select public.dispatch_reads_table('session_history_complete', false)));
create policy dispatch_read_login on public.session_moves as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('session_moves', false) and (select public.dispatch_reads_table('session_moves', false)));
create policy dispatch_read_login on public.session_projects as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('session_projects', false) and (select public.dispatch_reads_table('session_projects', false)));
create policy dispatch_read_login on public.session_reached_projects as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('session_reached_projects', false) and (select public.dispatch_reads_table('session_reached_projects', false)));
create policy dispatch_read_login on public.session_tuple_marks as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('session_tuple_marks', false) and (select public.dispatch_reads_table('session_tuple_marks', false)));
create policy dispatch_read_login on public.task_run_starts_fill_unreadable as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('task_run_starts_fill_unreadable', false) and (select public.dispatch_reads_table('task_run_starts_fill_unreadable', false)));
alter table only public.workflow_launch_task_texts enable row level security;
create policy dispatch_every_row on public.workflow_launch_task_texts using (true);
create policy dispatch_read_login on public.workflow_launch_task_texts as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_launch_task_texts', false) and (select public.dispatch_reads_table('workflow_launch_task_texts', false)));
alter table only public.workflow_merge_inclusions enable row level security;
create policy dispatch_every_row on public.workflow_merge_inclusions using (true);
create policy dispatch_read_login on public.workflow_merge_inclusions as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_merge_inclusions', false) and (select public.dispatch_reads_table('workflow_merge_inclusions', false)));
alter table only public.workflow_people_waits enable row level security;
create policy dispatch_every_row on public.workflow_people_waits using (true);
create policy dispatch_read_login on public.workflow_people_waits as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_people_waits', false) and (select public.dispatch_reads_table('workflow_people_waits', false)));
alter table only public.workflow_plan_cancellation_answers enable row level security;
create policy dispatch_every_row on public.workflow_plan_cancellation_answers using (true);
create policy dispatch_read_login on public.workflow_plan_cancellation_answers as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_plan_cancellation_answers', false) and (select public.dispatch_reads_table('workflow_plan_cancellation_answers', false)));
alter table only public.workflow_run_report_acceptances enable row level security;
create policy dispatch_every_row on public.workflow_run_report_acceptances using (true);
create policy dispatch_read_login on public.workflow_run_report_acceptances as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_run_report_acceptances', false) and (select public.dispatch_reads_table('workflow_run_report_acceptances', false)));
alter table only public.workflow_run_report_refusals enable row level security;
create policy dispatch_every_row on public.workflow_run_report_refusals using (true);
create policy dispatch_read_login on public.workflow_run_report_refusals as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_run_report_refusals', false) and (select public.dispatch_reads_table('workflow_run_report_refusals', false)));
alter table only public.workflow_step_fill enable row level security;
create policy dispatch_every_row on public.workflow_step_fill using (true);
create policy dispatch_read_login on public.workflow_step_fill as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_step_fill', false) and (select public.dispatch_reads_table('workflow_step_fill', false)));
alter table only public.workflow_step_order enable row level security;
create policy dispatch_every_row on public.workflow_step_order using (true);
create policy dispatch_read_login on public.workflow_step_order as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_step_order', false) and (select public.dispatch_reads_table('workflow_step_order', false)));
alter table only public.workflow_task_attempt_inputs enable row level security;
create policy dispatch_every_row on public.workflow_task_attempt_inputs using (true);
create policy dispatch_read_login on public.workflow_task_attempt_inputs as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_attempt_inputs', false) and (select public.dispatch_reads_table('workflow_task_attempt_inputs', false)));
alter table only public.workflow_task_attempt_keys enable row level security;
create policy dispatch_every_row on public.workflow_task_attempt_keys using (true);
create policy dispatch_read_login on public.workflow_task_attempt_keys as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_attempt_keys', false) and (select public.dispatch_reads_table('workflow_task_attempt_keys', false)));
alter table only public.workflow_task_attempt_keys_fill enable row level security;
create policy dispatch_every_row on public.workflow_task_attempt_keys_fill using (true);
create policy dispatch_read_login on public.workflow_task_attempt_keys_fill as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_attempt_keys_fill', false) and (select public.dispatch_reads_table('workflow_task_attempt_keys_fill', false)));
alter table only public.workflow_task_attempts enable row level security;
create policy dispatch_every_row on public.workflow_task_attempts using (true);
create policy dispatch_read_login on public.workflow_task_attempts as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_attempts', false) and (select public.dispatch_reads_table('workflow_task_attempts', false)));
alter table only public.workflow_task_carried_heads enable row level security;
create policy dispatch_every_row on public.workflow_task_carried_heads using (true);
create policy dispatch_read_login on public.workflow_task_carried_heads as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_carried_heads', false) and (select public.dispatch_reads_table('workflow_task_carried_heads', false)));
alter table only public.workflow_task_ci_failures enable row level security;
create policy dispatch_every_row on public.workflow_task_ci_failures using (true);
create policy dispatch_read_login on public.workflow_task_ci_failures as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_ci_failures', false) and (select public.dispatch_reads_table('workflow_task_ci_failures', false)));
alter table only public.workflow_task_defects enable row level security;
create policy dispatch_every_row on public.workflow_task_defects using (true);
create policy dispatch_read_login on public.workflow_task_defects as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_defects', false) and (select public.dispatch_reads_table('workflow_task_defects', false)));
alter table only public.workflow_task_failure_rounds enable row level security;
create policy dispatch_every_row on public.workflow_task_failure_rounds using (true);
create policy dispatch_read_login on public.workflow_task_failure_rounds as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_failure_rounds', false) and (select public.dispatch_reads_table('workflow_task_failure_rounds', false)));
alter table only public.workflow_task_github_readiness_owed enable row level security;
create policy dispatch_every_row on public.workflow_task_github_readiness_owed using (true);
create policy dispatch_read_login on public.workflow_task_github_readiness_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_github_readiness_owed', false) and (select public.dispatch_reads_table('workflow_task_github_readiness_owed', false)));
alter table only public.workflow_task_import_continuations enable row level security;
create policy dispatch_every_row on public.workflow_task_import_continuations using (true);
create policy dispatch_read_login on public.workflow_task_import_continuations as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_import_continuations', false) and (select public.dispatch_reads_table('workflow_task_import_continuations', false)));
alter table only public.workflow_task_imports enable row level security;
create policy dispatch_every_row on public.workflow_task_imports using (true);
create policy dispatch_read_login on public.workflow_task_imports as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_imports', false) and (select public.dispatch_reads_table('workflow_task_imports', false)));
alter table only public.workflow_task_pending_ci_failures enable row level security;
create policy dispatch_every_row on public.workflow_task_pending_ci_failures using (true);
create policy dispatch_read_login on public.workflow_task_pending_ci_failures as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_pending_ci_failures', false) and (select public.dispatch_reads_table('workflow_task_pending_ci_failures', false)));
alter table only public.workflow_task_pull_requests enable row level security;
create policy dispatch_every_row on public.workflow_task_pull_requests using (true);
create policy dispatch_read_login on public.workflow_task_pull_requests as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_pull_requests', false) and (select public.dispatch_reads_table('workflow_task_pull_requests', false)));
alter table only public.workflow_task_readiness_base_tips enable row level security;
create policy dispatch_every_row on public.workflow_task_readiness_base_tips using (true);
create policy dispatch_read_login on public.workflow_task_readiness_base_tips as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_readiness_base_tips', false) and (select public.dispatch_reads_table('workflow_task_readiness_base_tips', false)));
alter table only public.workflow_task_readiness_repositories enable row level security;
create policy dispatch_every_row on public.workflow_task_readiness_repositories using (true);
create policy dispatch_read_login on public.workflow_task_readiness_repositories as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_readiness_repositories', false) and (select public.dispatch_reads_table('workflow_task_readiness_repositories', false)));
alter table only public.workflow_task_return_refusals enable row level security;
create policy dispatch_every_row on public.workflow_task_return_refusals using (true);
create policy dispatch_read_login on public.workflow_task_return_refusals as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_return_refusals', false) and (select public.dispatch_reads_table('workflow_task_return_refusals', false)));
alter table only public.workflow_task_slots enable row level security;
create policy dispatch_every_row on public.workflow_task_slots using (true);
create policy dispatch_read_login on public.workflow_task_slots as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_slots', false) and (select public.dispatch_reads_table('workflow_task_slots', false)));
alter table only public.workflow_task_take_requests enable row level security;
create policy dispatch_every_row on public.workflow_task_take_requests using (true);
create policy dispatch_read_login on public.workflow_task_take_requests as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_take_requests', false) and (select public.dispatch_reads_table('workflow_task_take_requests', false)));
alter table only public.workflow_task_waits enable row level security;
create policy dispatch_every_row on public.workflow_task_waits using (true);
create policy dispatch_read_login on public.workflow_task_waits as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_task_waits', false) and (select public.dispatch_reads_table('workflow_task_waits', false)));
alter table only public.writing_check_events enable row level security;
create policy dispatch_every_row on public.writing_check_events using (true);
create policy dispatch_read_login on public.writing_check_events as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('writing_check_events', false) and (select public.dispatch_reads_table('writing_check_events', false)));
