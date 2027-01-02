-- The read login may not read these tables while its rules are on.
set local lock_timeout = '500ms';
lock table public.access_losses,
  public.agent_tokens,
  public.artifact_version_pass_owed,
  public.block_grammar_owed,
  public.check_state_pull_scope_owed,
  public.ci_event_parked,
  public.ci_lane_head_holds,
  public.ci_reconcile_passes,
  public.ci_repair_looks,
  public.ci_repair_outbox,
  public.document_scope_questions,
  public.dpop_proofs,
  public.duty_holds,
  public.duty_lease_generations,
  public.embedding_queue,
  public.event_delivery_publications,
  public.event_delivery_queue,
  public.event_delivery_state,
  public.event_recipients,
  public.github_read_attempts,
  public.github_read_claims,
  public.github_reader_proofs,
  public.graph_copies_run,
  public.issue_close_requests,
  public.issue_continuation_keys,
  public.issue_continuations,
  public.issue_facts_computed,
  public.issue_list_times,
  public.issue_resolved,
  public.meaning_vectors_owner_repairs,
  public.meaning_vectors_repeat_queue,
  public.meaning_vectors_residency,
  public.merge_group_cancel_calls,
  public.merge_group_cancel_events,
  public.merge_group_cancel_runs,
  public.new_issue_settings
  in access exclusive mode nowait;
alter table only public.access_losses enable row level security;
create policy dispatch_every_row on public.access_losses using (true);
create policy dispatch_read_login on public.access_losses as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('access_losses', false) and (select public.dispatch_reads_table('access_losses', false)));
alter table only public.agent_tokens enable row level security;
create policy dispatch_every_row on public.agent_tokens using (true);
create policy dispatch_read_login on public.agent_tokens as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('agent_tokens', false) and (select public.dispatch_reads_table('agent_tokens', false)));
alter table only public.artifact_version_pass_owed enable row level security;
create policy dispatch_every_row on public.artifact_version_pass_owed using (true);
create policy dispatch_read_login on public.artifact_version_pass_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('artifact_version_pass_owed', false) and (select public.dispatch_reads_table('artifact_version_pass_owed', false)));
create policy dispatch_read_login on public.block_grammar_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('block_grammar_owed', false) and (select public.dispatch_reads_table('block_grammar_owed', false)));
alter table only public.check_state_pull_scope_owed enable row level security;
create policy dispatch_every_row on public.check_state_pull_scope_owed using (true);
create policy dispatch_read_login on public.check_state_pull_scope_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('check_state_pull_scope_owed', false) and (select public.dispatch_reads_table('check_state_pull_scope_owed', false)));
alter table only public.ci_event_parked enable row level security;
create policy dispatch_every_row on public.ci_event_parked using (true);
create policy dispatch_read_login on public.ci_event_parked as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_event_parked', false) and (select public.dispatch_reads_table('ci_event_parked', false)));
alter table only public.ci_lane_head_holds enable row level security;
create policy dispatch_every_row on public.ci_lane_head_holds using (true);
create policy dispatch_read_login on public.ci_lane_head_holds as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_lane_head_holds', false) and (select public.dispatch_reads_table('ci_lane_head_holds', false)));
alter table only public.ci_reconcile_passes enable row level security;
create policy dispatch_every_row on public.ci_reconcile_passes using (true);
create policy dispatch_read_login on public.ci_reconcile_passes as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_reconcile_passes', false) and (select public.dispatch_reads_table('ci_reconcile_passes', false)));
alter table only public.ci_repair_looks enable row level security;
create policy dispatch_every_row on public.ci_repair_looks using (true);
create policy dispatch_read_login on public.ci_repair_looks as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_repair_looks', false) and (select public.dispatch_reads_table('ci_repair_looks', false)));
alter table only public.ci_repair_outbox enable row level security;
create policy dispatch_every_row on public.ci_repair_outbox using (true);
create policy dispatch_read_login on public.ci_repair_outbox as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('ci_repair_outbox', false) and (select public.dispatch_reads_table('ci_repair_outbox', false)));
create policy dispatch_read_login on public.document_scope_questions as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('document_scope_questions', false) and (select public.dispatch_reads_table('document_scope_questions', false)));
create policy dispatch_read_login on public.dpop_proofs as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('dpop_proofs', false) and (select public.dispatch_reads_table('dpop_proofs', false)));
alter table only public.duty_holds enable row level security;
create policy dispatch_every_row on public.duty_holds using (true);
create policy dispatch_read_login on public.duty_holds as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('duty_holds', false) and (select public.dispatch_reads_table('duty_holds', false)));
create policy dispatch_read_login on public.duty_lease_generations as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('duty_lease_generations', false) and (select public.dispatch_reads_table('duty_lease_generations', false)));
alter table only public.embedding_queue enable row level security;
create policy dispatch_every_row on public.embedding_queue using (true);
create policy dispatch_read_login on public.embedding_queue as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('embedding_queue', false) and (select public.dispatch_reads_table('embedding_queue', false)));
alter table only public.event_delivery_publications enable row level security;
create policy dispatch_every_row on public.event_delivery_publications using (true);
create policy dispatch_read_login on public.event_delivery_publications as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('event_delivery_publications', false) and (select public.dispatch_reads_table('event_delivery_publications', false)));
alter table only public.event_delivery_queue enable row level security;
create policy dispatch_every_row on public.event_delivery_queue using (true);
create policy dispatch_read_login on public.event_delivery_queue as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('event_delivery_queue', false) and (select public.dispatch_reads_table('event_delivery_queue', false)));
alter table only public.event_delivery_state enable row level security;
create policy dispatch_every_row on public.event_delivery_state using (true);
create policy dispatch_read_login on public.event_delivery_state as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('event_delivery_state', false) and (select public.dispatch_reads_table('event_delivery_state', false)));
alter table only public.event_recipients enable row level security;
create policy dispatch_every_row on public.event_recipients using (true);
create policy dispatch_read_login on public.event_recipients as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('event_recipients', false) and (select public.dispatch_reads_table('event_recipients', false)));
alter table only public.github_read_attempts enable row level security;
create policy dispatch_every_row on public.github_read_attempts using (true);
create policy dispatch_read_login on public.github_read_attempts as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('github_read_attempts', false) and (select public.dispatch_reads_table('github_read_attempts', false)));
create policy dispatch_read_login on public.github_read_claims as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('github_read_claims', false) and (select public.dispatch_reads_table('github_read_claims', false)));
create policy dispatch_read_login on public.github_reader_proofs as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('github_reader_proofs', false) and (select public.dispatch_reads_table('github_reader_proofs', false)));
create policy dispatch_read_login on public.graph_copies_run as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('graph_copies_run', false) and (select public.dispatch_reads_table('graph_copies_run', false)));
alter table only public.issue_close_requests enable row level security;
create policy dispatch_every_row on public.issue_close_requests using (true);
create policy dispatch_read_login on public.issue_close_requests as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('issue_close_requests', false) and (select public.dispatch_reads_table('issue_close_requests', false)));
alter table only public.issue_continuation_keys enable row level security;
create policy dispatch_every_row on public.issue_continuation_keys using (true);
create policy dispatch_read_login on public.issue_continuation_keys as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('issue_continuation_keys', false) and (select public.dispatch_reads_table('issue_continuation_keys', false)));
alter table only public.issue_continuations enable row level security;
create policy dispatch_every_row on public.issue_continuations using (true);
create policy dispatch_read_login on public.issue_continuations as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('issue_continuations', false) and (select public.dispatch_reads_table('issue_continuations', false)));
alter table only public.issue_facts_computed enable row level security;
create policy dispatch_every_row on public.issue_facts_computed using (true);
create policy dispatch_read_login on public.issue_facts_computed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('issue_facts_computed', false) and (select public.dispatch_reads_table('issue_facts_computed', false)));
alter table only public.issue_list_times enable row level security;
create policy dispatch_every_row on public.issue_list_times using (true);
create policy dispatch_read_login on public.issue_list_times as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('issue_list_times', false) and (select public.dispatch_reads_table('issue_list_times', false)));
alter table only public.issue_resolved enable row level security;
create policy dispatch_every_row on public.issue_resolved using (true);
create policy dispatch_read_login on public.issue_resolved as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('issue_resolved', false) and (select public.dispatch_reads_table('issue_resolved', false)));
create policy dispatch_read_login on public.meaning_vectors_owner_repairs as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('meaning_vectors_owner_repairs', false) and (select public.dispatch_reads_table('meaning_vectors_owner_repairs', false)));
alter table only public.meaning_vectors_repeat_queue enable row level security;
create policy dispatch_every_row on public.meaning_vectors_repeat_queue using (true);
create policy dispatch_read_login on public.meaning_vectors_repeat_queue as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('meaning_vectors_repeat_queue', false) and (select public.dispatch_reads_table('meaning_vectors_repeat_queue', false)));
alter table only public.meaning_vectors_residency enable row level security;
create policy dispatch_every_row on public.meaning_vectors_residency using (true);
create policy dispatch_read_login on public.meaning_vectors_residency as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('meaning_vectors_residency', false) and (select public.dispatch_reads_table('meaning_vectors_residency', false)));
alter table only public.merge_group_cancel_calls enable row level security;
create policy dispatch_every_row on public.merge_group_cancel_calls using (true);
create policy dispatch_read_login on public.merge_group_cancel_calls as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('merge_group_cancel_calls', false) and (select public.dispatch_reads_table('merge_group_cancel_calls', false)));
alter table only public.merge_group_cancel_events enable row level security;
create policy dispatch_every_row on public.merge_group_cancel_events using (true);
create policy dispatch_read_login on public.merge_group_cancel_events as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('merge_group_cancel_events', false) and (select public.dispatch_reads_table('merge_group_cancel_events', false)));
alter table only public.merge_group_cancel_runs enable row level security;
create policy dispatch_every_row on public.merge_group_cancel_runs using (true);
create policy dispatch_read_login on public.merge_group_cancel_runs as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('merge_group_cancel_runs', false) and (select public.dispatch_reads_table('merge_group_cancel_runs', false)));
alter table only public.new_issue_settings enable row level security;
create policy dispatch_every_row on public.new_issue_settings using (true);
create policy dispatch_read_login on public.new_issue_settings as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('new_issue_settings', false) and (select public.dispatch_reads_table('new_issue_settings', false)));
