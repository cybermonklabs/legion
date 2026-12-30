-- The columns that the migrations 20261229080002 to 20261229080130 of Dispatch 62.8.0 add, in one file under the last one's version. A table that a schema lacks is left out.
alter table if exists public.agent_sessions
  add column owner text,
  add column parties text[];
alter table if exists public.answer_agreements
  add column project_key text;
alter table if exists public.artifact_deletions
  add column subject_project text,
  add column owner text,
  add column parties text[];
alter table if exists public.artifact_retirements
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.artifact_reviews
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column writer_project text,
  add column writer_person text,
  add column writer_recorded boolean,
  add column writer_decides boolean,
  add column writer_project_known boolean,
  add column writer_origin text,
  add column recipient_project text;
alter table if exists public.artifact_version_counts
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.artifact_version_forms
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.artifact_versions
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column writer_project text,
  add column writer_person text,
  add column writer_recorded boolean,
  add column writer_decides boolean,
  add column writer_project_known boolean,
  add column writer_origin text,
  add column recipient_project text;
alter table if exists public.artifacts
  add column subject_project text,
  add column owner text,
  add column parties text[],
  add column writer_project text,
  add column writer_person text,
  add column writer_recorded boolean,
  add column writer_decides boolean,
  add column writer_project_known boolean,
  add column writer_origin text,
  add column recipient_project text;
alter table if exists public.ask_block_refs
  add column project_key text,
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.ask_block_state
  add column project_key text;
alter table if exists public.ask_block_texts
  add column project_key text;
alter table if exists public.ask_blocks
  add column project_key text;
alter table if exists public.ask_followers
  add column project_key text;
alter table if exists public.ask_rewrites
  add column project_key text;
alter table if exists public.asks
  add column project_key text;
alter table if exists public.block_refs
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.branch_commits
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.broadcasts
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[],
  add column writer_project text,
  add column writer_person text,
  add column writer_recorded boolean,
  add column writer_decides boolean,
  add column writer_project_known boolean,
  add column writer_origin text,
  add column recipient_project text;
alter table if exists public.check_result_retractions
  add column project_key text,
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.check_results
  add column project_key text,
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.check_state_serials
  add column project_key text;
alter table if exists public.check_state_sets
  add column project_key text,
  add column target_project_key text,
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.check_states
  add column project_key text,
  add column target_project_key text,
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.ci_check_map_heads
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.ci_check_maps
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.ci_check_runs
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.ci_check_suites
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.ci_commit_statuses
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.ci_merged_head_runs
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.ci_workflow_jobs
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.ci_workflow_runs
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.comment_block_refs
  add column project_key text,
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.comment_block_state
  add column project_key text;
alter table if exists public.comment_block_texts
  add column project_key text;
alter table if exists public.comment_blocks
  add column project_key text;
alter table if exists public.comment_deliveries
  add column project_key text,
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[],
  add column error_author jsonb;
alter table if exists public.comment_fallback_copies
  add column project_key text;
alter table if exists public.comment_list_marks
  add column project_key text;
alter table if exists public.comment_mentions
  add column project_key text;
alter table if exists public.comment_thread_follows
  add column project_key text;
alter table if exists public.comment_watermarks
  add column project_key text;
alter table if exists public.comments
  add column project_key text;
alter table if exists public.commit_holds
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.commit_pull_reads
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.decision_keeps
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column writer_project text,
  add column writer_person text,
  add column writer_recorded boolean,
  add column writer_decides boolean,
  add column writer_project_known boolean,
  add column writer_origin text,
  add column recipient_project text;
alter table if exists public.definitions
  add column subject_project text,
  add column owner text,
  add column parties text[],
  add column writer_project text,
  add column writer_person text,
  add column writer_recorded boolean,
  add column writer_decides boolean,
  add column writer_project_known boolean,
  add column writer_origin text,
  add column recipient_project text;
alter table if exists public.delivery_changes
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.delivery_intents
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[],
  add column writer_projects text[];
alter table if exists public.delivery_pull_requests
  add column deploy_id bigint,
  add column deploy_merge_sha text,
  add column deploy_attributed_at timestamptz,
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[],
  add column item_claim_issue_keys text[],
  add column item_claims_unread boolean,
  add column item_own_claimed boolean,
  add column item_words_unread boolean;
alter table if exists public.delivery_run_jobs
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.delivery_run_warnings
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.delivery_runs
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.deploys
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.design_gate_changes
  add column project_key text;
alter table if exists public.design_gate_publications
  add column project_key text;
alter table if exists public.design_gates
  add column project_key text;
alter table if exists public.doc_ask_block_authors
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.doc_checkpoints
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.doc_closed_edit_sources
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.doc_conditional_edit_queue
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.doc_guarded_ranges
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.doc_pending_authors
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.doc_refused_clients
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.doc_retired_clients
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.doc_snapshots
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.doc_updates
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.document_block_texts
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.document_block_versions
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.document_blocks
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.document_edit_notices
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.document_indexed_versions
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.document_search
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.embedding_issue_sources
  add column project_key text;
alter table if exists public.embedding_window_states
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.embeddings
  add column subject_project text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.event_write_ids
  add column project_key text;
alter table if exists public.events
  add column subject_project text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[],
  add column writer_project text,
  add column writer_person text,
  add column writer_recorded boolean,
  add column writer_decides boolean,
  add column writer_project_known boolean,
  add column writer_origin text,
  add column recipient_project text,
  add column source_rule_required boolean,
  add column words_unread boolean;
alter table if exists public.file_text
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.going_events
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.going_plan_landings
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.going_plan_rows
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.going_plans
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.going_request_posts
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.going_request_sources
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.going_requests
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[],
  add column writer_project text,
  add column writer_person text,
  add column writer_recorded boolean,
  add column writer_decides boolean,
  add column writer_project_known boolean,
  add column writer_origin text,
  add column recipient_project text;
alter table if exists public.going_run_events
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.going_run_steps
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.going_runs
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[],
  add column writer_project text,
  add column writer_person text,
  add column writer_recorded boolean,
  add column writer_decides boolean,
  add column writer_project_known boolean,
  add column writer_origin text,
  add column recipient_project text;
alter table if exists public.graph_nodes
  add column subject_project text,
  add column owner text,
  add column subject_parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.graph_tuples
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.handoffs
  add column project_key text;
alter table if exists public.issue_components
  add column project_key text;
alter table if exists public.issue_external_links
  add column project_key text;
alter table if exists public.issue_facts
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.issue_filings
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.issue_links
  add column project_key text,
  add column target_project_key text,
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.issue_resolved
  add column project_key text;
alter table if exists public.issue_role_holders
  add column project_key text;
alter table if exists public.issue_role_session_holders
  add column project_key text;
alter table if exists public.issue_sessions
  add column project_key text;
alter table if exists public.issue_task_progress_rules
  add column project_key text;
alter table if exists public.issues_never_appended
  add column project_key text;
alter table if exists public.item_person_mentions
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.kept_delivery_expiries
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.legion_reads
  add column projects text[];
alter table if exists public.merge_bot_merges
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.merge_bot_outcomes
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.merge_bot_pull_request_claims
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.merge_bot_queue_reads
  add column entries jsonb;
alter table if exists public.merge_bot_run_causes
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.merge_bot_staging_cancels
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.merge_bot_staging_left
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[],
  add column named_pull_requests integer[];
alter table if exists public.merge_bot_staging_pushes
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.merge_bot_stagings
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.merge_bot_tells
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.merge_bot_tree_checks
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.merge_window_code_owners
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.merge_window_events
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.merge_window_label_writes
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.merge_window_merge_groups
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.merge_window_repositories
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.merge_window_stack_lending
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.message_block_refs
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.message_block_state
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.message_blocks
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.message_deliveries
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[],
  add column error_author jsonb;
alter table if exists public.message_send_request_keys
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.messages
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[],
  add column writer_project text,
  add column writer_person text,
  add column writer_recorded boolean,
  add column writer_decides boolean,
  add column writer_project_known boolean,
  add column writer_origin text,
  add column recipient_project text,
  add column recipient_person text,
  add column recipient_decided text;
alter table if exists public.outbox_role_copy_expiries
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.post_body_history
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.priority_nodes
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.priority_tuples
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.project_access_changes
  add column project_key text;
alter table if exists public.pull_request_attribution_moves
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.pull_request_event_window_checks
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.pull_request_former_heads
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.pull_request_heads
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[],
  add column item_claim_issue_keys text[],
  add column item_claims_unread boolean,
  add column item_own_claimed boolean,
  add column item_words_unread boolean;
alter table if exists public.pull_request_reads_owed
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.pull_request_reviews
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.pull_request_window_checks
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.pull_request_window_facts
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.pull_request_window_files
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column source_rule_required boolean,
  add column words_unread boolean,
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.push_waits
  add column project_key text;
alter table if exists public.question_document_revisions
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.question_owner_revisions
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.question_version_revisions
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.reference_excerpt_freshness
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.reference_excerpt_owed
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.refs
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.request_key_steps
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.request_keys
  add column subject_project text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[],
  add column source_relation text,
  add column source_id text;
alter table if exists public.route_roster
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.search_coverage_issues
  add column project_key text;
alter table if exists public.search_items
  add column subject_project text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.search_text_versions
  add column subject_project text,
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.search_text_versions_spec
  add column project_key text;
alter table if exists public.session_owners
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.session_titles
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column writer_project text,
  add column writer_person text,
  add column writer_recorded boolean,
  add column writer_decides boolean,
  add column writer_project_known boolean,
  add column writer_origin text,
  add column recipient_project text,
  add column writer_actor jsonb;
alter table if exists public.user_agent_pin
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.user_agent_read
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.user_agent_reply_read
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.user_agent_state
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table if exists public.user_agent_thread_dismissed
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.user_ask_snooze
  add column project_key text;
alter table if exists public.user_document_reads
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column writer_project text,
  add column writer_person text,
  add column writer_recorded boolean,
  add column writer_decides boolean,
  add column writer_project_known boolean,
  add column writer_origin text,
  add column recipient_project text;
alter table if exists public.user_issue_state
  add column project_key text;
alter table if exists public.user_threads
  add column subject_project text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.word_questions
  add column subject_project text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.workflow_nodes
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column writer_project text,
  add column writer_person text,
  add column writer_recorded boolean,
  add column writer_decides boolean,
  add column writer_project_known boolean,
  add column writer_origin text,
  add column recipient_project text;
alter table if exists public.workflow_run_launch_seals
  add column project_key text;
alter table if exists public.workflow_run_launches
  add column project_key text;
alter table if exists public.workflow_run_reports
  add column project_key text;
alter table if exists public.workflow_tuples
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];
alter table if exists public.write_suggestions
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[],
  add column suggested_project_key text;
