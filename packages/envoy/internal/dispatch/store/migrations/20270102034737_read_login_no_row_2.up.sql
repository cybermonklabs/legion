-- The read login may not read these tables while its rules are on.
set local lock_timeout = '500ms';
lock table public.outbox_role_undelivered_notes,
  public.person_answers,
  public.person_node_hours,
  public.person_node_notes,
  public.person_nodes,
  public.podview_metric_cache,
  public.priority_members,
  public.project_repository_ids,
  public.pull_request_closes,
  public.pull_request_commit_read_heads,
  public.pull_request_deploys,
  public.pull_request_moves_owed,
  public.push_deliveries,
  public.push_subscriptions,
  public.reference_excerpt_backoff,
  public.refs_decisions_forms_owed,
  public.refs_forms_owed,
  public.refs_result_forms_owed,
  public.refs_store_forms_owed,
  public.repository_default_branch_read_retries,
  public.repository_default_branches,
  public.request_invocation_steps,
  public.request_invocations,
  public.request_key_steps,
  public.request_keys,
  public.route_roster_session_projects,
  public.search_item_lengths,
  public.search_items_bm25_terms,
  public.search_items_bm25_terms_fill,
  public.search_opened_hits,
  public.search_records,
  public.search_term_queue,
  public.search_term_stats,
  public.search_term_totals,
  public.search_upkeep_counts,
  public.search_upkeep_mark_texts,
  public.search_upkeep_marks
  in access exclusive mode nowait;
create policy dispatch_read_login on public.outbox_role_undelivered_notes as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('outbox_role_undelivered_notes', false) and (select public.dispatch_reads_table('outbox_role_undelivered_notes', false)));
alter table only public.person_answers enable row level security;
create policy dispatch_every_row on public.person_answers using (true);
create policy dispatch_read_login on public.person_answers as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('person_answers', false) and (select public.dispatch_reads_table('person_answers', false)));
alter table only public.person_node_hours enable row level security;
create policy dispatch_every_row on public.person_node_hours using (true);
create policy dispatch_read_login on public.person_node_hours as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('person_node_hours', false) and (select public.dispatch_reads_table('person_node_hours', false)));
alter table only public.person_node_notes enable row level security;
create policy dispatch_every_row on public.person_node_notes using (true);
create policy dispatch_read_login on public.person_node_notes as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('person_node_notes', false) and (select public.dispatch_reads_table('person_node_notes', false)));
alter table only public.person_nodes enable row level security;
create policy dispatch_every_row on public.person_nodes using (true);
create policy dispatch_read_login on public.person_nodes as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('person_nodes', false) and (select public.dispatch_reads_table('person_nodes', false)));
create policy dispatch_read_login on public.podview_metric_cache as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('podview_metric_cache', false) and (select public.dispatch_reads_table('podview_metric_cache', false)));
alter table only public.priority_members enable row level security;
create policy dispatch_every_row on public.priority_members using (true);
create policy dispatch_read_login on public.priority_members as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('priority_members', false) and (select public.dispatch_reads_table('priority_members', false)));
alter table only public.project_repository_ids enable row level security;
create policy dispatch_every_row on public.project_repository_ids using (true);
create policy dispatch_read_login on public.project_repository_ids as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('project_repository_ids', false) and (select public.dispatch_reads_table('project_repository_ids', false)));
alter table only public.pull_request_closes enable row level security;
create policy dispatch_every_row on public.pull_request_closes using (true);
create policy dispatch_read_login on public.pull_request_closes as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('pull_request_closes', false) and (select public.dispatch_reads_table('pull_request_closes', false)));
alter table only public.pull_request_commit_read_heads enable row level security;
create policy dispatch_every_row on public.pull_request_commit_read_heads using (true);
create policy dispatch_read_login on public.pull_request_commit_read_heads as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('pull_request_commit_read_heads', false) and (select public.dispatch_reads_table('pull_request_commit_read_heads', false)));
alter table only public.pull_request_deploys enable row level security;
create policy dispatch_every_row on public.pull_request_deploys using (true);
create policy dispatch_read_login on public.pull_request_deploys as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('pull_request_deploys', false) and (select public.dispatch_reads_table('pull_request_deploys', false)));
alter table only public.pull_request_moves_owed enable row level security;
create policy dispatch_every_row on public.pull_request_moves_owed using (true);
create policy dispatch_read_login on public.pull_request_moves_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('pull_request_moves_owed', false) and (select public.dispatch_reads_table('pull_request_moves_owed', false)));
create policy dispatch_read_login on public.push_deliveries as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('push_deliveries', false) and (select public.dispatch_reads_table('push_deliveries', false)));
create policy dispatch_read_login on public.push_subscriptions as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('push_subscriptions', false) and (select public.dispatch_reads_table('push_subscriptions', false)));
alter table only public.reference_excerpt_backoff enable row level security;
create policy dispatch_every_row on public.reference_excerpt_backoff using (true);
create policy dispatch_read_login on public.reference_excerpt_backoff as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('reference_excerpt_backoff', false) and (select public.dispatch_reads_table('reference_excerpt_backoff', false)));
alter table only public.refs_decisions_forms_owed enable row level security;
create policy dispatch_every_row on public.refs_decisions_forms_owed using (true);
create policy dispatch_read_login on public.refs_decisions_forms_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('refs_decisions_forms_owed', false) and (select public.dispatch_reads_table('refs_decisions_forms_owed', false)));
alter table only public.refs_forms_owed enable row level security;
create policy dispatch_every_row on public.refs_forms_owed using (true);
create policy dispatch_read_login on public.refs_forms_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('refs_forms_owed', false) and (select public.dispatch_reads_table('refs_forms_owed', false)));
alter table only public.refs_result_forms_owed enable row level security;
create policy dispatch_every_row on public.refs_result_forms_owed using (true);
create policy dispatch_read_login on public.refs_result_forms_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('refs_result_forms_owed', false) and (select public.dispatch_reads_table('refs_result_forms_owed', false)));
alter table only public.refs_store_forms_owed enable row level security;
create policy dispatch_every_row on public.refs_store_forms_owed using (true);
create policy dispatch_read_login on public.refs_store_forms_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('refs_store_forms_owed', false) and (select public.dispatch_reads_table('refs_store_forms_owed', false)));
alter table only public.repository_default_branch_read_retries enable row level security;
create policy dispatch_every_row on public.repository_default_branch_read_retries using (true);
create policy dispatch_read_login on public.repository_default_branch_read_retries as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('repository_default_branch_read_retries', false) and (select public.dispatch_reads_table('repository_default_branch_read_retries', false)));
alter table only public.repository_default_branches enable row level security;
create policy dispatch_every_row on public.repository_default_branches using (true);
create policy dispatch_read_login on public.repository_default_branches as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('repository_default_branches', false) and (select public.dispatch_reads_table('repository_default_branches', false)));
alter table only public.request_invocation_steps enable row level security;
create policy dispatch_every_row on public.request_invocation_steps using (true);
create policy dispatch_read_login on public.request_invocation_steps as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('request_invocation_steps', false) and (select public.dispatch_reads_table('request_invocation_steps', false)));
alter table only public.request_invocations enable row level security;
create policy dispatch_every_row on public.request_invocations using (true);
create policy dispatch_read_login on public.request_invocations as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('request_invocations', false) and (select public.dispatch_reads_table('request_invocations', false)));
alter table only public.request_key_steps enable row level security;
create policy dispatch_every_row on public.request_key_steps using (true);
create policy dispatch_read_login on public.request_key_steps as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('request_key_steps', false) and (select public.dispatch_reads_table('request_key_steps', false)));
alter table only public.request_keys enable row level security;
create policy dispatch_every_row on public.request_keys using (true);
create policy dispatch_read_login on public.request_keys as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('request_keys', false) and (select public.dispatch_reads_table('request_keys', false)));
create policy dispatch_read_login on public.route_roster_session_projects as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('route_roster_session_projects', false) and (select public.dispatch_reads_table('route_roster_session_projects', false)));
alter table only public.search_item_lengths enable row level security;
create policy dispatch_every_row on public.search_item_lengths using (true);
create policy dispatch_read_login on public.search_item_lengths as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_item_lengths', false) and (select public.dispatch_reads_table('search_item_lengths', false)));
alter table only public.search_items_bm25_terms enable row level security;
create policy dispatch_every_row on public.search_items_bm25_terms using (true);
create policy dispatch_read_login on public.search_items_bm25_terms as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_items_bm25_terms', false) and (select public.dispatch_reads_table('search_items_bm25_terms', false)));
create policy dispatch_read_login on public.search_items_bm25_terms_fill as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_items_bm25_terms_fill', false) and (select public.dispatch_reads_table('search_items_bm25_terms_fill', false)));
create policy dispatch_read_login on public.search_opened_hits as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_opened_hits', false) and (select public.dispatch_reads_table('search_opened_hits', false)));
create policy dispatch_read_login on public.search_records as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_records', false) and (select public.dispatch_reads_table('search_records', false)));
alter table only public.search_term_queue enable row level security;
create policy dispatch_every_row on public.search_term_queue using (true);
create policy dispatch_read_login on public.search_term_queue as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_term_queue', false) and (select public.dispatch_reads_table('search_term_queue', false)));
create policy dispatch_read_login on public.search_term_stats as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_term_stats', false) and (select public.dispatch_reads_table('search_term_stats', false)));
create policy dispatch_read_login on public.search_term_totals as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_term_totals', false) and (select public.dispatch_reads_table('search_term_totals', false)));
create policy dispatch_read_login on public.search_upkeep_counts as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_upkeep_counts', false) and (select public.dispatch_reads_table('search_upkeep_counts', false)));
alter table only public.search_upkeep_mark_texts enable row level security;
create policy dispatch_every_row on public.search_upkeep_mark_texts using (true);
create policy dispatch_read_login on public.search_upkeep_mark_texts as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_upkeep_mark_texts', false) and (select public.dispatch_reads_table('search_upkeep_mark_texts', false)));
alter table only public.search_upkeep_marks enable row level security;
create policy dispatch_every_row on public.search_upkeep_marks using (true);
create policy dispatch_read_login on public.search_upkeep_marks as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_upkeep_marks', false) and (select public.dispatch_reads_table('search_upkeep_marks', false)));
