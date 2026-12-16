-- The read role dispatch_reader reads Dispatch's tables by column, and only the columns a migration
-- names in a grant to it. A deployment makes its operators' read-only login a member of the role
-- and gives the role CONNECT on the database.
--
-- A column grant covers the columns it names alone. So a column a later migration adds, and a
-- table or a view a later migration makes, are unreadable to the role until that migration, or one
-- after it, grants them: `grant select (<column>, ...) on <table> to dispatch_reader;`. Grant a
-- column that holds no credential, key, token, hash of a token or other secret, in the migration
-- that adds it. The role holds no table privilege, no write, no privilege on a sequence and no
-- default privilege, and is a member of no role (store's dispatch_reader_test.go,
-- TestTheReadRoleHoldsNoGrantThatReachesALaterColumn), so nothing but such a grant reaches a later
-- column.
--
-- This migration grants every column of every table and view of schema public but these, which
-- were already withheld from the read login or which a person could use to act as someone:
--   - agent_read_tokens.token_hash and agent_tokens.token_hash, the SHA-256 of each token;
--   - github_connections.access_token and refresh_token, a person's sealed GitHub tokens;
--   - github_pending_links.nonce, the state of a GitHub link that has not completed;
--   - people.refresh_token, a person's refresh token.
-- So each read the read login made before keeps working (dispatch_reader_test.go,
-- TestTheReadRoleReadsEveryColumnButTheWithheldAtItsMigration). A partition is read through its
-- partitioned table, and gets no grant of its own. schema_migrations is the migration runner's
-- table, not a migration's, and the runner grants its columns after each run's migrations
-- (read_role.go, grantVersionTable).
--
-- A deployment may already have given the role SELECT on every table and a default privilege of
-- the owner on each later table and schema. The revokes below end those grants. Where the role
-- does not exist, the migration makes it. A deployment whose migration login cannot make a role
-- makes it first, as the AWS bootstrap does (packages/envoy/infra/aws/dispatch_bootstrap.sh.tmpl).
--
-- A grant takes no lock that an ordinary read or write of the table waits on. Rollback is an image
-- rollback: no build reads the role's grants, and they change no row.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    create role dispatch_reader nologin;
  end if;
exception when duplicate_object or unique_violation then
  -- Another database of this server made the role between the test and the create.
  null;
end
$$;

revoke all on all tables in schema public from dispatch_reader;
revoke all on all sequences in schema public from dispatch_reader;
alter default privileges revoke all on tables from dispatch_reader;
alter default privileges revoke all on schemas from dispatch_reader;
grant usage on schema public to dispatch_reader;

grant select (scrubbed_at) on access_events_scrubbed to dispatch_reader;
grant select (group_name, person) on access_group_members to dispatch_reader;
grant select (name, owner, created_at) on access_groups to dispatch_reader;
grant select (id, owner, name, prefix, scopes, created_at, last_used_at, revoked_at) on
  agent_read_tokens to dispatch_reader;
grant select (id, owner, name, prefix, created_at, last_used_at, revoked_at, scopes, projects) on
  agent_tokens to dispatch_reader;
grant select (delivery_id, effect, applied_at) on applied_deliveries to dispatch_reader;
grant select (id, project_key, commit, imported_at, files) on architecture_snapshots to
  dispatch_reader;
grant select (project_key, repo, branch, enabled, installation_id, created_by, created_at,
  last_sync_at, last_commit, last_error, last_tree_sha, id) on architecture_sources to
  dispatch_reader;
grant select (artifact_id, deleted_at, deleted_by, delete_count) on artifact_deletions to
  dispatch_reader;
grant select (artifact_id, retired_at, last_retired_at, updates_through, versions_through) on
  artifact_retirements to dispatch_reader;
grant select (id, artifact_id, version, state, actor, reason, ask_id, created_at, event_seq,
  kind, content_sha256, content_sha256_source, carries_version) on artifact_reviews to
  dispatch_reader;
grant select (id, artifact_id, number, markdown, content, mime, size, sha256, authors, named,
  summary, created_at, search, doc_update_version, head_version, doc_update_row, document_token,
  renderer_version, renamed_by_delete, accepted_from) on artifact_versions to dispatch_reader;
grant select (id, issue_key, slug, name, kind, is_primary, created_by, created_at, project_key,
  ref_key, last_seq, session_id, role) on artifacts to dispatch_reader;
grant select (ask_id, block_id, from_node, to_kind, to_id, kind, created_at, source_seq) on
  ask_block_refs to dispatch_reader;
grant select (ask_id, revision, next_block, body_sha256, owed_at, windows_owed_at) on
  ask_block_state to dispatch_reader;
grant select (ask_id, block_id, revision, text) on ask_block_texts to dispatch_reader;
grant select (ask_id, block_id, node_id, "position", type, text_sha256, excerpt, created_at,
  made_at, made_by, changed_revision, changed_at, removed_at) on ask_blocks to dispatch_reader;
grant select (ask_id, session_id, since, node_kind, node_address) on ask_followers to
  dispatch_reader;
grant select (ask_id, run, state, asked_by, original, question_message, reason, calls,
  started_at, finished_at) on ask_rewrites to dispatch_reader;
grant select (id, issue_key, author, question, options, multiple, urgency, anchor, state, answer,
  created_at, resolution, artifact_id, edited_at, kind, approval, block_id, block_artifact_id,
  search, handed_back_reply_id, written_version, asked_of, asked_of_by, asked_of_at, node_kind,
  node_address) on asks to dispatch_reader;
grant select (kind, id, enqueued_at) on block_grammar_owed to dispatch_reader;
grant select (build_commit, event_id, object_nodes_owed_at, another_build_seen, marking_rule,
  event_at) on block_index_event_cursors to dispatch_reader;
grant select (artifact_id, block_id, from_node, to_kind, to_id, kind, created_at,
  created_version, source_seq, to_types, node_kind, node_address) on block_refs to dispatch_reader;
grant select (repo, branch, sha, on_branch, checked_at) on branch_commits to dispatch_reader;
grant select (id, author, body, delivery, created_at) on broadcasts to dispatch_reader;
grant select (email, issuer, subject, holder_subject, generation, recorded_at, tried_at, done_at)
  on broker_revocations to dispatch_reader;
grant select (email, issuer, subject, run, signin_epoch, bound_at) on browser_principals to
  dispatch_reader;
grant select (result_id, reason, session, actor, created_at, event_seq) on
  check_result_retractions to dispatch_reader;
grant select (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
  check_sha256, role, surface, run, observed, commit_sha, negative_control, failed, skipped,
  excluded, verdict, screenshots, session, actor, created_at, event_seq, commit_repo,
  check_subject, check_program) on check_results to dispatch_reader;
grant select (issue_key, serial) on check_state_serials to dispatch_reader;
grant select (issue_key, repo, head_sha, check_artifact_id, checks, pull_requests, event_seq) on
  check_state_sets to dispatch_reader;
grant select (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state,
  reason, roles, ci_case, event_seq) on check_states to dispatch_reader;
grant select (id, issue_key, due_at, failures) on check_states_owed to dispatch_reader;
grant select (id, instance, started_at, ended_at, outcome, graphql_queries, graphql_points,
  rest_requests, rest_not_modified, heads_over_rest, records, heads, heads_known,
  cursor_repository, cursor_from, cursor_number, cursor_rest, cursor_counted) on
  ci_reconcile_passes to dispatch_reader;
grant select (comment_id, block_id, from_node, to_kind, to_id, kind, created_at, source_seq) on
  comment_block_refs to dispatch_reader;
grant select (comment_id, revision, next_block, body_sha256, owed_at, windows_owed_at) on
  comment_block_state to dispatch_reader;
grant select (comment_id, block_id, revision, text) on comment_block_texts to dispatch_reader;
grant select (comment_id, block_id, node_id, "position", type, text_sha256, excerpt, created_at,
  made_at, changed_revision, changed_at, removed_at) on comment_blocks to dispatch_reader;
grant select (comment_id, target, attempt, delivery, session_id, envelope_id, state, error,
  resolve_error, reply_id, created_at, claimed_at, duplicate) on comment_deliveries to
  dispatch_reader;
grant select (comment_id, destination, event_id, session_id, target, created_at, next_attempt_at,
  attempt_count, settled_at, published) on comment_fallback_copies to dispatch_reader;
grant select (issue_key, artifact_id, comment_id, seq) on comment_list_marks to dispatch_reader;
grant select (comment_id, target, delivery, resolved_session_id) on comment_mentions to
  dispatch_reader;
grant select (comment_id, session_id, follows, since) on comment_thread_follows to
  dispatch_reader;
grant select (issue_key, artifact_id, seq) on comment_watermarks to dispatch_reader;
grant select (id, issue_key, author, body, anchor, reply_to, resolved, suggestion, created_at,
  ask_id, artifact_id, search, resolved_by, resolved_at, edited_at, turn, written_version,
  replies_to_block, answers, node_kind, node_address, deleted_at, deleted_by, replies_to_quote,
  replies_to_occurrence) on comments to dispatch_reader;
grant select (repo, commit_sha, merge_sha, holds, checked_at) on commit_holds to dispatch_reader;
grant select (repo, sha, not_before, answered) on commit_pull_reads to dispatch_reader;
grant select (project_key, from_id, to_id) on component_depends to dispatch_reader;
grant select (project_key, id, made_at, changed_at, digest) on component_facts to dispatch_reader;
grant select (project_key, id, title, prose, parent, external, paths, snapshot_id, source_id) on
  components to dispatch_reader;
grant select (path, content, size, sha256, created_at) on dashboard_assets to dispatch_reader;
grant select (build, path) on dashboard_build_assets to dispatch_reader;
grant select (build, entry, commit, first_started_at, last_started_at, owner_lock_protocol,
  last_live_at) on dashboard_builds to dispatch_reader;
grant select (artifact_id, block_id, text_sha256, changed_version, kept_by, kept_at) on
  decision_keeps to dispatch_reader;
grant select (id, person, ask_id, artifact_id, version, project, words, inputs, definitions,
  failure, calls, writer, agent_question, agent_answer, agent_answered_at, created_at,
  question_owed) on definitions to dispatch_reader;
grant select (seq, at, kind, run_kind, repo, ref, t_old, t_new) on delivery_changes to
  dispatch_reader;
grant select (id, at, kind, run_kind, repo, ref, t_old, t_new) on delivery_changes_pending to
  dispatch_reader;
grant select (repo, number, title, url, author, created_at, merged_at, first_commit_at,
  merge_commit_sha, additions, deletions, rework, issue_key, sessions, partial, unfetchable_at,
  unfetchable_reason, updated_at, attribution_title_keys, attribution_cited_issues,
  attribution_branch_keys, attribution_commit_keys, attribution_checked_at, deployed_event_at,
  attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_inputs_stale,
  facts_refused_at, attribution_tried_at, attribution_head_repo, attribution_gone_since,
  attribution_retry_after) on delivery_pull_requests to dispatch_reader;
grant select (issue_key, revision) on delivery_rank_issue_revisions to dispatch_reader;
grant select (project_key, revision) on delivery_rank_project_revisions to dispatch_reader;
grant select (step, scope, through, updated_at, began_at) on delivery_reconcile_progress to
  dispatch_reader;
grant select (repo, run_id, name, started_at, completed_at, conclusion, apply_step,
  apply_step_conclusion) on delivery_run_jobs to dispatch_reader;
grant select (repo, run_id, job_names, apply_step) on delivery_run_warnings to dispatch_reader;
grant select (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, completed_at,
  conclusion, url, jobs_unfetchable_at, jobs_unfetchable_reason, head_branch, event, jobs_complete,
  created_at, run_attempt) on delivery_runs to dispatch_reader;
grant select (session_id, group_id) on delivery_session_group_members to dispatch_reader;
grant select (id, name, created_by, created_at, updated_by, updated_at) on
  delivery_session_groups to dispatch_reader;
grant select (singleton, deploy_repo, deploy_workflow_path, pr_checks_workflow_path,
  population_authors, excluded_repos, last_event_at, last_reconcile_at, last_error, updated_by,
  updated_at, staging_e2e_job_name, staging_apply_job_name, pr_checks_rollup_job_name,
  production_job_names, production_apply_step_name) on delivery_settings to dispatch_reader;
grant select (id, repo, program, commit_sha, deployed_at, source, run_id, run_attempt,
  run_completed_at, url, recorded_at, recorded_by, fanned_out_at, fan_out_cursor, generation,
  image_digest, config_fingerprint) on deploys to dispatch_reader;
grant select (issue, step, artifact_id, holds) on design_gates to dispatch_reader;
grant select (artifact_id, block_id, actor, recorded_at) on doc_ask_block_authors to
  dispatch_reader;
grant select (artifact_id, ceiling, state) on doc_checkpoints to dispatch_reader;
grant select (artifact_id, last_actor) on doc_closed_edit_sources to dispatch_reader;
grant select (artifact_id) on doc_compaction_owed to dispatch_reader;
grant select (artifact_id, process_id, queued) on doc_conditional_edit_queue to dispatch_reader;
grant select (artifact_id, actor_kind, actor_id, actor, written_through) on doc_pending_authors
  to dispatch_reader;
grant select (artifact_id, client) on doc_retired_clients to dispatch_reader;
grant select (artifact_id, marked_at, last_actor, last_person, tried_at) on
  doc_settlements_pending to dispatch_reader;
grant select (artifact_id, name, version, state, created_at) on doc_snapshots to dispatch_reader;
grant select (artifact_id, version, update, created_at, content_changed) on doc_updates to
  dispatch_reader;
grant select (artifact_id, block_id, version, text) on document_block_texts to dispatch_reader;
grant select (artifact_id, version, windows_owed_at, store_version, store_owed_at,
  store_owed_rule) on document_block_versions to dispatch_reader;
grant select (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version,
  changed_at, created_at, node_kind, node_address, parent_block_id) on document_blocks to
  dispatch_reader;
grant select (artifact_id, from_version, to_version, editors, last_editor, due_at) on
  document_edit_notices to dispatch_reader;
grant select (artifact_id, version) on document_indexed_versions to dispatch_reader;
grant select (artifact_id, number, created_at, search) on document_search to dispatch_reader;
grant select (singleton, artifact_id, done) on document_search_backfill to dispatch_reader;
grant select (jti, htu, expires_at) on dpop_proofs to dispatch_reader;
grant select (name, holder, token, expires_at) on duty_holds to dispatch_reader;
grant select (lease, boundary, period_ns) on duty_passes to dispatch_reader;
grant select (one, identity, since) on embedder_active to dispatch_reader;
grant select (key, source) on embedding_issue_sources to dispatch_reader;
grant select (kind, owner_key, block_state, written_at) on embedding_window_states to
  dispatch_reader;
grant select (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding,
  attempt_count, confirmed_failures, next_attempt_at, dead, embedded_at, created_at, pending_since,
  dead_model, covers, project_key) on embeddings to dispatch_reader;
grant select (singleton, kind, id, done) on embeddings_project_key_backfill to dispatch_reader;
grant select (id, tokens_available, last_refill_at) on embeddings_rate_limit to dispatch_reader;
grant select (id, safe, safe_at, updated_at) on event_horizon to dispatch_reader;
grant select (write_id, event_id, issue_key, created_at) on event_write_ids to dispatch_reader;
grant select (id, issue_key, seq, type, actor, payload, notify, published_at, created_at,
  artifact_id, attempt_count, next_attempt_at, published_destinations, project_key, publish_error,
  refused_destinations, owed_keys, owed_seq) on events to dispatch_reader;
grant select (issuer, subject, state, github_user_id, github_login, access_expires_at,
  refresh_expires_at, connection_generation, token_generation, refresh_claimant,
  refresh_claim_until, updated_at) on github_connections to dispatch_reader;
grant select (person, issuer, subject, connection_generation, created_at, consumed_at) on
  github_pending_links to dispatch_reader;
grant select (scope, until, strikes, updated_at, struck_at) on github_rate_limits to
  dispatch_reader;
grant select (read, at, succeeded, cause) on github_read_attempts to dispatch_reader;
grant select (read_key, repository, claimant, lease_until) on github_read_claims to
  dispatch_reader;
grant select (issuer, subject, github_user_id, connection_generation, token_generation,
  repository, repository_generation, granted, validated_at) on github_reader_proofs to
  dispatch_reader;
grant select (repository, repository_id, generation) on github_repository_generations to
  dispatch_reader;
grant select (repository, repository_id, visibility, generation, validated_at) on
  github_repository_visibility to dispatch_reader;
grant select (cache_key, repository, commit_sha, path, content, undrawable, charge, used_at) on
  github_snippet_files to dispatch_reader;
grant select (cache_key, repository, blob, commit_sha, path, resolved_at) on github_snippet_refs
  to dispatch_reader;
grant select (request_id, sequence, name, data, created_at) on going_events to dispatch_reader;
grant select (request_id, comment_id, message_id) on going_request_posts to dispatch_reader;
grant select (id, author, project, words, created_at, ends_at) on going_requests to
  dispatch_reader;
grant select (event_id, recorded_at, marking_rule) on graph_backfill_horizon to dispatch_reader;
grant select (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq) on graph_edges to
  dispatch_reader;
grant select (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event,
  project_key, parties) on graph_nodes to dispatch_reader;
grant select (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event,
  legacy_source_seq, asserted) on graph_tuples to dispatch_reader;
grant select (id, issue_key, phase, version, body, author, created_at, check_states_serial) on
  handoffs to dispatch_reader;
grant select (issue_key, project_key, component_id) on issue_component_members to dispatch_reader;
grant select (issue_key, mode, reason, created_at, updated_at) on issue_components to
  dispatch_reader;
grant select (issue_key, url, kind) on issue_external_links to dispatch_reader;
grant select (project_key, issue_key, opened_at, closed_at, hours_by_phase, work_hours,
  review_rounds, root_key, tree_depth, slot_hours, waiting_reason, work_first_at, work_last_at,
  updated_at, backlog_or_icebox_hours, queued_hours, started_at, merged_at, bars, idle_by_role,
  slot_wait_hours, sent_back, implementing_after_first_review, testing_after_first_review,
  children, repo, as_of, growth, written_build, plan_tuples, run_tuples) on issue_facts to
  dispatch_reader;
grant select (project_key, computed_at, computed_rows, computed_build) on issue_facts_computed to
  dispatch_reader;
grant select (name, "position", at, updated_at) on issue_facts_cursor to dispatch_reader;
grant select (issue_key, project_key, filed_at, filer_role, filer_issue, filer_phase, class,
  root_key, written_build) on issue_filings to dispatch_reader;
grant select (issue_key, kind, target_key, created_at) on issue_links to dispatch_reader;
grant select (issue_key, repo, repo_too_deep, priority, priority_source, component_owner) on
  issue_resolved to dispatch_reader;
grant select (singleton, cursor, migration_xid, done, completed_at) on issue_resolved_fill to
  dispatch_reader;
grant select (issue_key, role, session, recorded_at, daemon_proven) on issue_role_holders to
  dispatch_reader;
grant select (issue_key, role, session, claim, works_step, recorded_at) on
  issue_role_session_holders to dispatch_reader;
grant select (issue_key, session_id, first_at) on issue_sessions to dispatch_reader;
grant select (singleton, issue_key, seq) on issue_sessions_fill to dispatch_reader;
grant select (issue_key, counted_version, rule) on issue_task_progress_rules to dispatch_reader;
grant select (key, project_key, number, title, status, labels, parent_key, route, created_by,
  created_at, updated_at, closed_at, last_seq, search, rank, priority, assignee, claimed_by,
  claimed_at, tasks_done, tasks_total, tasks_version, title_lexemes, repo, last_event_at,
  last_event_at_seq, due_date) on issues to dispatch_reader;
grant select (envelope_id, role, post_kind, post_id, forward_unconfirmed, recorded_at) on
  kept_delivery_expiries to dispatch_reader;
grant select (project, issue_key, field, value, observed_at) on legion_current to dispatch_reader;
grant select (project, state_url, run, last_seq, read_reasons, read_owed, last_read_started_at,
  read_holder, read_holds, state_id, schema_version, previous_state_id, previous_state_url,
  foreign_state_ids, released_holders, skipped_state_ids, skipped_seqs) on legion_event_cursors to
  dispatch_reader;
grant select (project, first_seq, last_seq, run, state_id, at, bytes, events) on
  legion_event_parts to dispatch_reader;
grant select (id, project, issue_key, field, value, observed_at) on legion_observations to
  dispatch_reader;
grant select (id, project, read_at, ok, error, bytes, kind, reason, recorded_at) on legion_reads
  to dispatch_reader;
grant select (project, state_url, created_by, updated_at) on legion_settings to dispatch_reader;
grant select (email, generation, recorded_at, tried_at, done_at) on machine_login_revocations to
  dispatch_reader;
grant select (project_key, kind, id, owner_id, author_kind, model, embedding, embedding_prefix)
  on meaning_vectors to dispatch_reader;
grant select (singleton, kind, id, done, paused, requires_backup, backup_ref) on
  meaning_vectors_fill to dispatch_reader;
grant select (id, kind, owner_id, queued_at, seen_at) on meaning_vectors_owner_repairs to
  dispatch_reader;
grant select (repo, id, pass_at, judgement, base_sha, members, size, left_out, mode) on
  merge_bot_groups to dispatch_reader;
grant select (repo, judgement) on merge_bot_judgements to dispatch_reader;
grant select (repo, claimed_at) on merge_bot_outcome_claims to dispatch_reader;
grant select (repo, number, head, kind, ended_at, group_sha, group_id, run, test) on
  merge_bot_outcomes to dispatch_reader;
grant select (repo, read_at, groups) on merge_bot_queue_reads to dispatch_reader;
grant select (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled) on
  merge_bot_run_causes to dispatch_reader;
grant select (repo, staging, n, run, work, observed_at) on merge_bot_staging_cancels to
  dispatch_reader;
grant select (repo, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal) on
  merge_bot_staging_claims to dispatch_reader;
grant select (repo, staging, number, head, issue_key, reason, run, test, told_at) on
  merge_bot_staging_left to dispatch_reader;
grant select (repo, prefix_key, staging, prefix_length, is_whole) on merge_bot_staging_prefixes
  to dispatch_reader;
grant select (repo, staging, n, ref, reason, retry, intended_at, sent_at, run, completed_at,
  dispatch_started_at, dispatch_refusals, dispatch_refusal, dispatch_intent) on
  merge_bot_staging_pushes to dispatch_reader;
grant select (repo, id, group_id, half_of, base_sha, members, sha, tree, commits, retried,
  first_failure, verdict, halves, started_at, ended_at, refs_deleted_at, tree_heads_recorded_at,
  unknown_reason, hold_count, unit_count, consumed_halves, ended_mode, cooldown_count,
  told_members) on merge_bot_stagings to dispatch_reader;
grant select (repo, number, head, staging, comment_id, told_at) on merge_bot_tells to
  dispatch_reader;
grant select (repo, id, kind, head_sha, head_ref, base_sha, members, verdict, staging, state,
  check_run, ci_run, ci_sends, conclusion, intended_at, sending_at, done_at, claimant, number,
  check_runs, reconcile_active, reconciled_at) on merge_bot_tree_checks to dispatch_reader;
grant select (repo, claimed_at) on merge_bot_tree_claims to dispatch_reader;
grant select (repo, run_id, delivery_guid, state, attempt_owner, attempted_at, http_status,
  answered_at) on merge_group_cancel_calls to dispatch_reader;
grant select (id, delivery_key, source_guid, repo, workflow, action, head_ref, head_sha,
  base_ref, base_sha, reason, issued_at, received_at, next_due_at, first_snapshot_at,
  first_branch_sha, first_base_sha, second_snapshot_at, second_branch_sha, second_base_sha,
  owner_token, claim_expires_at, request_deadline, waiting_worker, decided_at, outcome) on
  merge_group_cancel_events to dispatch_reader;
grant select (repo, head_sha, head_ref, base_sha, received_at, destroyed_at) on
  merge_window_merge_groups to dispatch_reader;
grant select (repo, completed, pending, retry_at, failures, watched_at, mint_retry_at,
  mint_give_way_since) on merge_window_passes to dispatch_reader;
grant select (id, installation, attempted_at, repo, head_sha, unresolved, creates_run,
  received_run_id, observe_after, success_held_until) on merge_window_post_attempts to
  dispatch_reader;
grant select (repo, read_at, entries) on merge_window_queues to dispatch_reader;
grant select (repo, default_branch, base_sha, required_checks, read_at) on
  merge_window_repositories to dispatch_reader;
grant select (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at,
  confirmed) on merge_window_verdicts to dispatch_reader;
grant select (message_id, block_id, from_node, to_kind, to_id, kind, created_at, source_seq) on
  message_block_refs to dispatch_reader;
grant select (message_id, body_sha256, owed_at, windows_owed_at) on message_block_state to
  dispatch_reader;
grant select (message_id, block_id, node_id, "position", type, text_sha256, excerpt, created_at,
  made_at, changed_at, removed_at) on message_blocks to dispatch_reader;
grant select (message_id, attempt, delivery, session_id, envelope_id, state, error, reply_id,
  created_at, claimed_at, duplicate, requested_by, accepted_at, accepted_as, urgency,
  connected_only, withdrawn_at, command_outcome, command_outcome_at) on message_deliveries to
  dispatch_reader;
grant select (message_id, send_request_key) on message_send_request_keys to dispatch_reader;
grant select (id, issue_key, author, body, created_at, search, in_reply_to, target, broadcast_id,
  broadcast_position, replies_to_block, edited_at, deleted_at, deleted_by, replies_to_quote,
  replies_to_occurrence) on messages to dispatch_reader;
grant select (id, created_at, project_key, actor_kind, actor_id, outcome, reason, force, title,
  spec, spec_sha256, parent_key, issue_key, candidates, refuse_score, nudge_score, build_commit,
  read_ms, read_stage) on near_copy_checks to dispatch_reader;
grant select (id, sequence, stream_id) on outbox_kept_expiry_cursor to dispatch_reader;
grant select (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at,
  received_at, next_attempt_at, attempt_count, settled_at, outcome) on outbox_role_copy_expiries to
  dispatch_reader;
grant select (event_id, role, issue_key, artifact_id, event_type, keeps, reason, item_ref,
  window_opened_at, noted_at, posted_at, message_id, next_attempt_at, attempt_count) on
  outbox_role_undelivered_notes to dispatch_reader;
grant select (singleton, seen_at) on owner_lock_legacy_mark to dispatch_reader;
grant select (id, ran_at, unlinked, moved) on parent_status_fix to dispatch_reader;
grant select (email, signed_in_at, confirmed_at, sub, member_kind, name, signin_epoch) on people
  to dispatch_reader;
grant select (id, comment_id, message_id, body, edited_by, edited_at) on post_body_history to
  dispatch_reader;
grant select (priority_id, issue_key, own, inherited, project_key, status, closed_at, claimed,
  last_seq, last_event_at, last_event_at_seq, rank, created_at) on priority_members to
  dispatch_reader;
grant select (singleton, cursor, migration_xid, done, completed_at) on
  priority_members_fields_fill to dispatch_reader;
grant select (singleton, cursor, migration_xid, done, completed_at) on priority_members_fill to
  dispatch_reader;
grant select (singleton, cursor, migration_xid, done, completed_at) on
  priority_members_order_fill to dispatch_reader;
grant select (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
  on priority_nodes to dispatch_reader;
grant select (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) on
  priority_tuples to dispatch_reader;
grant select (project_key, principal_kind, principal, added_by, added_at) on project_access to
  dispatch_reader;
grant select (event_id, principal, owner, visibility) on project_access_changes to
  dispatch_reader;
grant select (project_key, session, written_at, publication_revision, published_session) on
  project_controllers to dispatch_reader;
grant select (project_key, rank_order) on project_rank_orders to dispatch_reader;
grant select (project_key, marked_at) on project_role_holder_marks to dispatch_reader;
grant select (key, name, next_number, created_at, last_seq, default_assignee, gated_steps, owner,
  visibility, slack_channels, slack_channels_changed_at, default_repo, proven_sessions) on projects
  to dispatch_reader;
grant select (repo, number, from_key, to_key, source, queued_at) on
  pull_request_attribution_moves to dispatch_reader;
grant select (id, repo, number, issue_key, rule, status, entry_event, idle_since, entered_at,
  comment_id, commented_at, close_sent_at, closed_at, refused_at, dropped_at, attempted_at) on
  pull_request_closes to dispatch_reader;
grant select (repo, number, merge_sha, deploy_id, attributed_at) on pull_request_deploys to
  dispatch_reader;
grant select (repo, number, head_sha, event_at, left_at) on pull_request_former_heads to
  dispatch_reader;
grant select (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
  title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at, ci_read_sha,
  github_read_at, attribution_refused_at, attribution_absent_at, github_read_order,
  ci_record_expires_at, ci_gave_up_sha, closed_at, opened_at, head_before_sha,
  attribution_complete) on pull_request_heads to dispatch_reader;
grant select (repo, number, generation, due_at) on pull_request_link_reads to dispatch_reader;
grant select (repo, number, reason, reads, owed_at, revision, refused_as, refused_since,
  linked_revision, unreadable_revision) on pull_request_reads_owed to dispatch_reader;
grant select (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
  on pull_request_reviews to dispatch_reader;
grant select (repo, number, head_sha, head_ref, head_repo, base_ref, title, body,
  commit_messages, updated_at, read_at, title_keys, cited_issues, branch_keys, commit_keys,
  body_trailer_keys, commit_trailer_keys, reading, head_repo_id, base_repo_id) on
  pull_request_texts to dispatch_reader;
grant select (repo, number, head_sha, settlement, failed_checks, unread, updated_at) on
  pull_request_window_checks to dispatch_reader;
grant select (repo, number, head_sha, draft, queued, queue_head, queue_request, queue_retry_at,
  cross_repository, stack_head, stack_base, stack_number, stack_base_ref, unread, event_at,
  updated_at, closed_head, conflicting_head, conflicting_base_ref, approval_history,
  approval_history_at, approval_check_head, approval_check_name, approval_check_run_id,
  approval_check_app_id, approval_check_conclusion, approval_check_completed_at,
  approval_check_answered, approval_check_asked, approval_check_asked_at, mergeable_head,
  mergeable_base_ref, mergeable_read_at) on pull_request_window_facts to dispatch_reader;
grant select (artifact_id, weight, xid) on question_document_revisions to dispatch_reader;
grant select (issue_key, artifact_id, weight, xid) on question_owner_revisions to dispatch_reader;
grant select (project_key, weight, xid) on question_project_revisions to dispatch_reader;
grant select (artifact_id, number, weight, xid) on question_version_revisions to dispatch_reader;
grant select (artifact_id, version, attempts, next_attempt_at) on reference_excerpt_backoff to
  dispatch_reader;
grant select (artifact_id, version) on reference_excerpt_freshness to dispatch_reader;
grant select (artifact_id, version) on reference_excerpt_owed to dispatch_reader;
grant select (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq, excerpt_block_id,
  excerpt_text, excerpt_version) on refs to dispatch_reader;
grant select (kind, id, enqueued_at) on refs_decisions_forms_owed to dispatch_reader;
grant select (kind, id, enqueued_at) on refs_decisions_forms_seed_owed to dispatch_reader;
grant select (kind, id, enqueued_at) on refs_forms_owed to dispatch_reader;
grant select (kind, id, enqueued_at) on refs_grammar_owed to dispatch_reader;
grant select (kind, id, enqueued_at) on refs_result_forms_owed to dispatch_reader;
grant select (kind, id, enqueued_at) on refs_store_forms_owed to dispatch_reader;
grant select (id, created_at, project_key, source_kind, source_issue_key, source_artifact_id,
  source_ask_id, source_block_id, actor_kind, actor_id, outcome, search, reason, terms, keyword_ms,
  meaning_ms, total_ms, related_count) on related_checks to dispatch_reader;
grant select (repo, project, created_by, created_at, is_default, renamed_to) on repo_projects to
  dispatch_reader;
grant select (id, login, idempotency_key, entry, moved) on request_key_steps to dispatch_reader;
grant select (login, idempotency_key, request_digest, method, path, attempt, leased_at, status,
  headers, response, recovery, committed_at, created_at) on request_keys to dispatch_reader;
grant select (id, answered, sessions, sent_at, expires_at, reason, retry_after, reason_sent_at)
  on route_roster to dispatch_reader;
grant select (id, projects) on route_roster_session_projects to dispatch_reader;
grant select (kind, model, matched, dead, items) on search_coverage_counts to dispatch_reader;
grant select (id, kind, model, matched, dead, items) on search_coverage_deltas to dispatch_reader;
grant select (id, done_at) on search_coverage_filled to dispatch_reader;
grant select (key, has_text, matched, model, dead, waited_since, inputs) on
  search_coverage_issues to dispatch_reader;
grant select (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name,
  text, search) on search_items to dispatch_reader;
grant select (kind, id, chunks, lens, stamp) on search_items_bm25_counts to dispatch_reader;
grant select (singleton, kind, id, done, force, completed_at) on search_items_bm25_fill to
  dispatch_reader;
grant select (singleton, kind, id, done, completed_at) on search_items_fill to dispatch_reader;
grant select (id, kind, item_id) on search_items_queue to dispatch_reader;
grant select (id, search_id, rank, kind, item_id, opened_at) on search_opened_hits to
  dispatch_reader;
grant select (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters,
  keywords_only, page_limit, page_offset, total, broadened, shape, result_kinds, result_ids,
  fallback_reason, embedder, text_version, steps, total_us, embed_us, status, http_status,
  pipeline_version) on search_records to dispatch_reader;
grant select (id, xid, kind, issue_key, artifact_id, item_id, old_search) on search_term_queue to
  dispatch_reader;
grant select (project_key, lexeme, ndoc) on search_term_stats to dispatch_reader;
grant select (project_key, items, refreshed_at, snapshot, snapshot_at) on search_term_totals to
  dispatch_reader;
grant select (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from,
  spec_artifact_id, spec_version, search) on search_text_versions to dispatch_reader;
grant select (id, event_id, event_at, reach, holder, rules, updated_at, token) on
  search_text_versions_fill to dispatch_reader;
grant select (id, event_seq, spec_vector, spec_vector_bytes, fill_token) on
  search_text_versions_spec to dispatch_reader;
grant select (seq, commit, announced_at, published_at, tuple_kinds) on server_build_announcements
  to dispatch_reader;
grant select (instance) on server_process_excerpts_owed_by_document to dispatch_reader;
grant select (instance, keyword_spec_vectors) on server_process_keyword_spec_vectors to
  dispatch_reader;
grant select (instance, read_since) on server_process_mergeable_barriers to dispatch_reader;
grant select (instance, commit, dashboard_build, signing_keys, started_at, heartbeat_at,
  schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol,
  legion_state_intake) on server_processes to dispatch_reader;
grant select (session_id, login, first_at) on session_owners to dispatch_reader;
grant select (session_id, project_key, first_at) on session_projects to dispatch_reader;
grant select (filled_at) on session_projects_filled to dispatch_reader;
grant select (session_id, project_key, first_at) on session_reached_projects to dispatch_reader;
grant select (session_id, title, titled_at) on session_titles to dispatch_reader;
grant select (singleton, session_id) on session_titles_backfill to dispatch_reader;
grant select (id, seq, project_key, repository, check_id, commit_sha, procedure_digest, job, leg,
  check_run_id, run_id, attempt, verdict, attestation, session, recorded_at) on spec_check_results
  to dispatch_reader;
grant select (repository, run_id, attempt, project_key, workflow_path, event, head_sha, outcome,
  reason_code, reason, results, read_at) on spec_check_run_reads to dispatch_reader;
grant select (project_key, repo, branch, enabled, created_by, created_at, updated_at) on
  spec_sources to dispatch_reader;
grant select (singleton, event_id) on suggestion_outcome_cursor to dispatch_reader;
grant select (build_commit, version, last_started) on text_tree_builds to dispatch_reader;
grant select (version, through, done, kind, after_owner, after_id) on text_tree_rebuild to
  dispatch_reader;
grant select (sum, mode, version, tree, created_at) on text_trees to dispatch_reader;
grant select (login, session_id, pinned_at) on user_agent_pin to dispatch_reader;
grant select (login, session_id, read_through) on user_agent_read to dispatch_reader;
grant select (login, session_id, reply_id) on user_agent_reply_read to dispatch_reader;
grant select (login, session_id, cleared_before) on user_agent_state to dispatch_reader;
grant select (login, message_id, dismissed_at) on user_agent_thread_dismissed to dispatch_reader;
grant select (login, ask_id, snoozed_until) on user_ask_snooze to dispatch_reader;
grant select (login, artifact_id, version, read_at) on user_document_reads to dispatch_reader;
grant select (login, issue_key, pinned, last_read_seq, dismissed, seq) on user_issue_state to
  dispatch_reader;
grant select (login, generation) on user_sessions to dispatch_reader;
grant select (login, thread_id, kind, project_key, issue_key, artifact_id, read_through,
  replied_at, last_reply_id, unread, dismissed_at, version) on user_threads to dispatch_reader;
grant select (id, source, text_key, event_id, person, project, written_at, day, kind, answers,
  verdict, about_words, words, model, state, attempts, next_attempt_at, last_error, created_at) on
  word_questions to dispatch_reader;
grant select (singleton, event_id) on word_records_cursor to dispatch_reader;
grant select (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
  on workflow_nodes to dispatch_reader;
grant select (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) on
  workflow_tuples to dispatch_reader;
grant select (id, created_at, source_kind, source_issue_key, source_artifact_id, source_ask_id,
  actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_issue_key, outcome,
  outcome_detail, outcome_at, swept) on write_suggestions to dispatch_reader;
grant select (id, created_at, route, method, actor_kind, actor_id, act_session, token_id,
  outcome, rules, fields, detail, project, write_id, reader) on writing_check_events to
  dispatch_reader;
