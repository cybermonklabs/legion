-- The read login may not read these tables while a project is private or being made private.
set local lock_timeout = '500ms';
lock table public.anchor_artifact_spelling_fill,
  public.applied_deliveries,
  public.artifact_version_pass_sweep,
  public.branch_commits,
  public.check_run_post_attempts,
  public.check_run_verdicts,
  public.check_states_owed,
  public.ci_check_map_heads,
  public.ci_check_maps,
  public.ci_check_runs,
  public.ci_check_suites,
  public.ci_commit_statuses,
  public.ci_event_held,
  public.ci_head_evidence,
  public.ci_lane_covers,
  public.ci_receipt_debts,
  public.ci_workflow_jobs,
  public.ci_workflow_runs,
  public.commit_holds,
  public.commit_pull_reads,
  public.deploys,
  public.embedding_window_membership_owed,
  public.embedding_window_membership_repair,
  public.event_recipients_written,
  public.file_text_search_owed,
  public.github_repository_generations,
  public.github_repository_visibility,
  public.github_snippet_files,
  public.github_snippet_refs,
  public.key_fill_control,
  public.key_fills,
  public.meaning_vectors_fill,
  public.meaning_vectors_stale_sweep,
  public.pull_request_event_window_checks,
  public.pull_request_link_reads,
  public.pull_request_reviews,
  public.question_document_removals,
  public.refs_decisions_forms_seed_owed,
  public.refs_grammar_owed,
  public.refs_one_source_owed,
  public.refs_one_source_seed_cursor,
  public.refs_one_source_seed_owed,
  public.row_security_switch,
  public.search_items_unwritten,
  public.search_upkeep_enqueues,
  public.search_upkeep_issues,
  public.search_upkeep_state,
  public.server_process_session_recording,
  public.table_copies,
  public.table_copy_open,
  public.task_progress_owed,
  public.text_tree_rebuild,
  public.workflow_run_report_notices
  in access exclusive mode nowait;
create policy dispatch_read_login on public.anchor_artifact_spelling_fill as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('anchor_artifact_spelling_fill', true) and (select public.dispatch_reads_table('anchor_artifact_spelling_fill', true)));
alter table only public.applied_deliveries enable row level security;
create policy dispatch_every_row on public.applied_deliveries using (true);
create policy dispatch_read_login on public.applied_deliveries as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('applied_deliveries', true) and (select public.dispatch_reads_table('applied_deliveries', true)));
create policy dispatch_read_login on public.artifact_version_pass_sweep as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('artifact_version_pass_sweep', true) and (select public.dispatch_reads_table('artifact_version_pass_sweep', true)));
alter table only public.branch_commits enable row level security;
create policy dispatch_every_row on public.branch_commits using (true);
create policy dispatch_read_login on public.branch_commits as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('branch_commits', true) and (select public.dispatch_reads_table('branch_commits', true)));
alter table only public.check_run_post_attempts enable row level security;
create policy dispatch_every_row on public.check_run_post_attempts using (true);
create policy dispatch_read_login on public.check_run_post_attempts as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('check_run_post_attempts', true) and (select public.dispatch_reads_table('check_run_post_attempts', true)));
alter table only public.check_run_verdicts enable row level security;
create policy dispatch_every_row on public.check_run_verdicts using (true);
create policy dispatch_read_login on public.check_run_verdicts as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('check_run_verdicts', true) and (select public.dispatch_reads_table('check_run_verdicts', true)));
alter table only public.check_states_owed enable row level security;
create policy dispatch_every_row on public.check_states_owed using (true);
create policy dispatch_read_login on public.check_states_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('check_states_owed', true) and (select public.dispatch_reads_table('check_states_owed', true)));
alter table only public.ci_check_map_heads enable row level security;
create policy dispatch_every_row on public.ci_check_map_heads using (true);
create policy dispatch_read_login on public.ci_check_map_heads as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_check_map_heads', true) and (select public.dispatch_reads_table('ci_check_map_heads', true)));
alter table only public.ci_check_maps enable row level security;
create policy dispatch_every_row on public.ci_check_maps using (true);
create policy dispatch_read_login on public.ci_check_maps as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_check_maps', true) and (select public.dispatch_reads_table('ci_check_maps', true)));
alter table only public.ci_check_runs enable row level security;
create policy dispatch_every_row on public.ci_check_runs using (true);
create policy dispatch_read_login on public.ci_check_runs as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_check_runs', true) and (select public.dispatch_reads_table('ci_check_runs', true)));
alter table only public.ci_check_suites enable row level security;
create policy dispatch_every_row on public.ci_check_suites using (true);
create policy dispatch_read_login on public.ci_check_suites as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_check_suites', true) and (select public.dispatch_reads_table('ci_check_suites', true)));
alter table only public.ci_commit_statuses enable row level security;
create policy dispatch_every_row on public.ci_commit_statuses using (true);
create policy dispatch_read_login on public.ci_commit_statuses as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_commit_statuses', true) and (select public.dispatch_reads_table('ci_commit_statuses', true)));
alter table only public.ci_event_held enable row level security;
create policy dispatch_every_row on public.ci_event_held using (true);
create policy dispatch_read_login on public.ci_event_held as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_event_held', true) and (select public.dispatch_reads_table('ci_event_held', true)));
alter table only public.ci_head_evidence enable row level security;
create policy dispatch_every_row on public.ci_head_evidence using (true);
create policy dispatch_read_login on public.ci_head_evidence as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_head_evidence', true) and (select public.dispatch_reads_table('ci_head_evidence', true)));
alter table only public.ci_lane_covers enable row level security;
create policy dispatch_every_row on public.ci_lane_covers using (true);
create policy dispatch_read_login on public.ci_lane_covers as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_lane_covers', true) and (select public.dispatch_reads_table('ci_lane_covers', true)));
alter table only public.ci_receipt_debts enable row level security;
create policy dispatch_every_row on public.ci_receipt_debts using (true);
create policy dispatch_read_login on public.ci_receipt_debts as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_receipt_debts', true) and (select public.dispatch_reads_table('ci_receipt_debts', true)));
alter table only public.ci_workflow_jobs enable row level security;
create policy dispatch_every_row on public.ci_workflow_jobs using (true);
create policy dispatch_read_login on public.ci_workflow_jobs as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_workflow_jobs', true) and (select public.dispatch_reads_table('ci_workflow_jobs', true)));
alter table only public.ci_workflow_runs enable row level security;
create policy dispatch_every_row on public.ci_workflow_runs using (true);
create policy dispatch_read_login on public.ci_workflow_runs as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_workflow_runs', true) and (select public.dispatch_reads_table('ci_workflow_runs', true)));
alter table only public.commit_holds enable row level security;
create policy dispatch_every_row on public.commit_holds using (true);
create policy dispatch_read_login on public.commit_holds as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('commit_holds', true) and (select public.dispatch_reads_table('commit_holds', true)));
alter table only public.commit_pull_reads enable row level security;
create policy dispatch_every_row on public.commit_pull_reads using (true);
create policy dispatch_read_login on public.commit_pull_reads as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('commit_pull_reads', true) and (select public.dispatch_reads_table('commit_pull_reads', true)));
alter table only public.deploys enable row level security;
create policy dispatch_every_row on public.deploys using (true);
create policy dispatch_read_login on public.deploys as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('deploys', true) and (select public.dispatch_reads_table('deploys', true)));
create policy dispatch_read_login on public.embedding_window_membership_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('embedding_window_membership_owed', true) and (select public.dispatch_reads_table('embedding_window_membership_owed', true)));
create policy dispatch_read_login on public.embedding_window_membership_repair as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('embedding_window_membership_repair', true) and (select public.dispatch_reads_table('embedding_window_membership_repair', true)));
alter table only public.event_recipients_written enable row level security;
create policy dispatch_every_row on public.event_recipients_written using (true);
create policy dispatch_read_login on public.event_recipients_written as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('event_recipients_written', true) and (select public.dispatch_reads_table('event_recipients_written', true)));
create policy dispatch_read_login on public.file_text_search_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('file_text_search_owed', true) and (select public.dispatch_reads_table('file_text_search_owed', true)));
create policy dispatch_read_login on public.github_repository_generations as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('github_repository_generations', true) and (select public.dispatch_reads_table('github_repository_generations', true)));
create policy dispatch_read_login on public.github_repository_visibility as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('github_repository_visibility', true) and (select public.dispatch_reads_table('github_repository_visibility', true)));
create policy dispatch_read_login on public.github_snippet_files as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('github_snippet_files', true) and (select public.dispatch_reads_table('github_snippet_files', true)));
create policy dispatch_read_login on public.github_snippet_refs as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('github_snippet_refs', true) and (select public.dispatch_reads_table('github_snippet_refs', true)));
create policy dispatch_read_login on public.key_fill_control as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('key_fill_control', true) and (select public.dispatch_reads_table('key_fill_control', true)));
create policy dispatch_read_login on public.key_fills as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('key_fills', true) and (select public.dispatch_reads_table('key_fills', true)));
alter table only public.meaning_vectors_fill enable row level security;
create policy dispatch_every_row on public.meaning_vectors_fill using (true);
create policy dispatch_read_login on public.meaning_vectors_fill as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('meaning_vectors_fill', true) and (select public.dispatch_reads_table('meaning_vectors_fill', true)));
create policy dispatch_read_login on public.meaning_vectors_stale_sweep as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('meaning_vectors_stale_sweep', true) and (select public.dispatch_reads_table('meaning_vectors_stale_sweep', true)));
alter table only public.pull_request_event_window_checks enable row level security;
create policy dispatch_every_row on public.pull_request_event_window_checks using (true);
create policy dispatch_read_login on public.pull_request_event_window_checks as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('pull_request_event_window_checks', true) and (select public.dispatch_reads_table('pull_request_event_window_checks', true)));
alter table only public.pull_request_link_reads enable row level security;
create policy dispatch_every_row on public.pull_request_link_reads using (true);
create policy dispatch_read_login on public.pull_request_link_reads as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('pull_request_link_reads', true) and (select public.dispatch_reads_table('pull_request_link_reads', true)));
alter table only public.pull_request_reviews enable row level security;
create policy dispatch_every_row on public.pull_request_reviews using (true);
create policy dispatch_read_login on public.pull_request_reviews as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('pull_request_reviews', true) and (select public.dispatch_reads_table('pull_request_reviews', true)));
create policy dispatch_read_login on public.question_document_removals as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('question_document_removals', true) and (select public.dispatch_reads_table('question_document_removals', true)));
alter table only public.refs_decisions_forms_seed_owed enable row level security;
create policy dispatch_every_row on public.refs_decisions_forms_seed_owed using (true);
create policy dispatch_read_login on public.refs_decisions_forms_seed_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('refs_decisions_forms_seed_owed', true) and (select public.dispatch_reads_table('refs_decisions_forms_seed_owed', true)));
alter table only public.refs_grammar_owed enable row level security;
create policy dispatch_every_row on public.refs_grammar_owed using (true);
create policy dispatch_read_login on public.refs_grammar_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('refs_grammar_owed', true) and (select public.dispatch_reads_table('refs_grammar_owed', true)));
alter table only public.refs_one_source_owed enable row level security;
create policy dispatch_every_row on public.refs_one_source_owed using (true);
create policy dispatch_read_login on public.refs_one_source_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('refs_one_source_owed', true) and (select public.dispatch_reads_table('refs_one_source_owed', true)));
alter table only public.refs_one_source_seed_cursor enable row level security;
create policy dispatch_every_row on public.refs_one_source_seed_cursor using (true);
create policy dispatch_read_login on public.refs_one_source_seed_cursor as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('refs_one_source_seed_cursor', true) and (select public.dispatch_reads_table('refs_one_source_seed_cursor', true)));
alter table only public.refs_one_source_seed_owed enable row level security;
create policy dispatch_every_row on public.refs_one_source_seed_owed using (true);
create policy dispatch_read_login on public.refs_one_source_seed_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('refs_one_source_seed_owed', true) and (select public.dispatch_reads_table('refs_one_source_seed_owed', true)));
create policy dispatch_read_login on public.row_security_switch as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('row_security_switch', true) and (select public.dispatch_reads_table('row_security_switch', true)));
alter table only public.search_items_unwritten enable row level security;
create policy dispatch_every_row on public.search_items_unwritten using (true);
create policy dispatch_read_login on public.search_items_unwritten as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_items_unwritten', true) and (select public.dispatch_reads_table('search_items_unwritten', true)));
create policy dispatch_read_login on public.search_upkeep_enqueues as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_upkeep_enqueues', true) and (select public.dispatch_reads_table('search_upkeep_enqueues', true)));
create policy dispatch_read_login on public.search_upkeep_issues as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_upkeep_issues', true) and (select public.dispatch_reads_table('search_upkeep_issues', true)));
create policy dispatch_read_login on public.search_upkeep_state as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_upkeep_state', true) and (select public.dispatch_reads_table('search_upkeep_state', true)));
create policy dispatch_read_login on public.server_process_session_recording as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('server_process_session_recording', true) and (select public.dispatch_reads_table('server_process_session_recording', true)));
create policy dispatch_read_login on public.table_copies as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('table_copies', true) and (select public.dispatch_reads_table('table_copies', true)));
create policy dispatch_read_login on public.table_copy_open as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('table_copy_open', true) and (select public.dispatch_reads_table('table_copy_open', true)));
alter table only public.task_progress_owed enable row level security;
create policy dispatch_every_row on public.task_progress_owed using (true);
create policy dispatch_read_login on public.task_progress_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('task_progress_owed', true) and (select public.dispatch_reads_table('task_progress_owed', true)));
create policy dispatch_read_login on public.text_tree_rebuild as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('text_tree_rebuild', true) and (select public.dispatch_reads_table('text_tree_rebuild', true)));
alter table only public.workflow_run_report_notices enable row level security;
create policy dispatch_every_row on public.workflow_run_report_notices using (true);
create policy dispatch_read_login on public.workflow_run_report_notices as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_run_report_notices', true) and (select public.dispatch_reads_table('workflow_run_report_notices', true)));
