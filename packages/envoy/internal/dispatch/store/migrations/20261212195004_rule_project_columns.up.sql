-- 20261212195004_rule_project_columns.up.sql — nullable copied-project columns for row security.
--
-- #6138's policy of each table of R1's class finds a row's project by a read of another table for
-- each row (dispatch_artifact_visible, dispatch_ref_visible, ...). This change copies onto each such
-- row the project that its rule reads, and a later migration gives each table a policy that compares
-- the copy with the viewer's projects once per statement. Here each table gets its copies, named as
-- plan section 1 gives them:
--
--   - rule_project, on each table whose rule reads one project: the issue's (group I), the issue's
--     or the document's (O, A), the document's (D), the ask's (K), the comment's (C), the
--     message's (M, MC, PB), the result's issue's (CR), the event's owner's (E, EC), the going
--     request's (GR), the embedding window's owner's (EW), the workflow node's issue's (WF), the
--     queue row's arm's (Q), and the issue's of a pull request's row (RI);
--   - rule_project and target_rule_project on issue_links, its two issues (L);
--   - from_rule_project and to_rule_project on graph_tuples, refs, workflow_tuples,
--     priority_tuples and pull_request_attribution_moves, one for each end its rule reads (GT, R,
--     WF, PR, RI); workflow_tuples' to_rule_project is always empty, since its rule reads no project
--     of the to end;
--   - priority_nodes.rule_project, always empty, since its rule reads no project: workflowstore's
--     TestTheTablesAreThePriorityShape holds workflow_nodes and workflow_tuples to priority_nodes
--     and priority_tuples column for column (P11).
-- embeddings and graph_nodes keep their own project_key, which their rules read as the row's own
-- project (P6), and pull_request_link_reads, whose rule admits a row by either of two sources,
-- holds no copy (spec v59's R1). dispatch_rule_project_columns (migration (1b)) lists each table's
-- columns of this change.
-- Source projects constrain parties and sessions in addition to their access rule; they are
-- separate from the primary copies so readers cannot mistake them for project ownership.
--
-- Each copy is a nullable text column with no default, no constraint and no foreign key, so ALTER
-- TABLE adds it in the catalog alone and rewrites no row, whatever the table's size (pgmigrate's
-- catalog-only kinds). No trigger sets it yet: a row written after this migration and before the
-- triggers of a later migration holds empty copies, which the fill's first pass sets, and no policy
-- reads a copy until the fill has turned reading on (migration (0c)). The release before names its
-- columns in every insert and select of these tables but its whole-row reads, whose outer statement
-- lists its columns (plan section 8), so it neither reads nor writes a copy. Rollback is an image
-- rollback: the columns stay empty under the release before.
--
-- Locks: each ALTER takes its table ACCESS EXCLUSIVE until commit; no row is read. A request can
-- read artifacts before artifact_versions (api/issue_as_of.go), opposite to these ALTERs, and
-- close a cycle while the migration holds artifact_versions and waits for artifacts. As in
-- 20261109022248, 500 ms is shorter than deadlock_timeout (1 s): the migration gives up first with
-- 55P03 and nothing applied, which the runner retries, rather than either side losing with 40P01.
-- The runner's earlier SHARE UPDATE EXCLUSIVE locks keep their own 2 s bound; ordinary reads
-- wait on none of those first locks.
set local lock_timeout = '500ms';

alter table public.artifact_reviews add column rule_project text;
alter table public.artifact_versions add column rule_project text;
alter table public.artifacts add column rule_project text;
alter table public.ask_block_refs add column rule_project text;
alter table public.ask_block_state add column rule_project text;
alter table public.ask_block_texts add column rule_project text;
alter table public.ask_blocks add column rule_project text;
alter table public.ask_followers add column rule_project text;
alter table public.asks add column rule_project text;
alter table public.block_refs add column rule_project text;
alter table public.check_result_retractions add column rule_project text;
alter table public.check_results add column rule_project text;
alter table public.comment_block_refs add column rule_project text;
alter table public.comment_block_state add column rule_project text;
alter table public.comment_block_texts add column rule_project text;
alter table public.comment_blocks add column rule_project text;
alter table public.comment_deliveries add column rule_project text;
alter table public.comment_fallback_copies add column rule_project text;
alter table public.comment_mentions add column rule_project text;
alter table public.comment_thread_follows add column rule_project text;
alter table public.comment_watermarks add column rule_project text;
alter table public.comments add column rule_project text;
alter table public.decision_keeps add column rule_project text;
alter table public.delivery_pull_requests add column rule_project text;
alter table public.design_gates add column rule_project text;
alter table public.doc_ask_block_authors add column rule_project text;
alter table public.doc_checkpoints add column rule_project text;
alter table public.doc_closed_edit_sources add column rule_project text;
alter table public.doc_conditional_edit_queue add column rule_project text;
alter table public.doc_pending_authors add column rule_project text;
alter table public.doc_retired_clients add column rule_project text;
alter table public.doc_snapshots add column rule_project text;
alter table public.doc_updates add column rule_project text;
alter table public.document_block_texts add column rule_project text;
alter table public.document_block_versions add column rule_project text;
alter table public.document_blocks add column rule_project text;
alter table public.document_edit_notices add column rule_project text;
alter table public.document_indexed_versions add column rule_project text;
alter table public.document_search add column rule_project text;
alter table public.embedding_issue_sources add column rule_project text;
alter table public.embedding_window_states add column rule_project text;
alter table public.events add column rule_project text;
alter table public.going_events add column rule_project text;
alter table public.going_request_posts add column rule_project text;
alter table public.graph_tuples add column from_rule_project text, add column to_rule_project text;
alter table public.handoffs add column rule_project text;
alter table public.issue_components add column rule_project text;
alter table public.issue_external_links add column rule_project text;
alter table public.issue_links add column rule_project text, add column target_rule_project text;
alter table public.issue_role_holders add column rule_project text;
alter table public.issue_sessions add column rule_project text;
alter table public.message_block_refs add column rule_project text;
alter table public.message_block_state add column rule_project text;
alter table public.message_blocks add column rule_project text;
alter table public.message_deliveries add column rule_project text;
alter table public.messages add column rule_project text;
alter table public.outbox_role_copy_expiries add column rule_project text;
alter table public.outbox_role_undelivered_notes add column rule_project text;
alter table public.post_body_history add column rule_project text;
alter table public.priority_nodes add column rule_project text;
alter table public.priority_tuples add column from_rule_project text, add column to_rule_project text;
alter table public.project_access_changes add column rule_project text;
alter table public.pull_request_attribution_moves add column from_rule_project text, add column to_rule_project text;
alter table public.pull_request_heads add column rule_project text;
alter table public.pull_request_reads_owed add column rule_project text;
alter table public.pull_request_texts add column rule_project text;
alter table public.reference_excerpt_freshness add column rule_project text;
alter table public.reference_excerpt_owed add column rule_project text;
alter table public.refs add column from_rule_project text, add column to_rule_project text;
alter table public.search_coverage_issues add column rule_project text;
alter table public.search_term_queue add column rule_project text;
alter table public.user_agent_thread_dismissed add column rule_project text;
alter table public.user_ask_snooze add column rule_project text;
alter table public.user_document_reads add column rule_project text;
alter table public.user_issue_state add column rule_project text;
alter table public.workflow_nodes add column rule_project text;
alter table public.workflow_tuples add column from_rule_project text, add column to_rule_project text;
alter table public.write_suggestions add column rule_project text;

alter table public.artifact_retirements add column rule_project text;
alter table public.ask_rewrites add column rule_project text;
alter table public.definitions add column rule_project text;
alter table public.event_write_ids add column rule_project text;
alter table public.graph_nodes add column rule_project text, add column check_rule_project text;
alter table public.graph_tuples add column from_check_rule_project text, add column to_check_rule_project text;
alter table public.issue_role_session_holders add column rule_project text;
alter table public.kept_delivery_expiries add column rule_project text;
alter table public.message_send_request_keys add column rule_project text;
alter table public.question_document_revisions add column rule_project text;
alter table public.question_owner_revisions add column rule_project text;
alter table public.question_version_revisions add column rule_project text;
alter table public.search_text_versions_spec add column rule_project text;

alter table public.message_block_refs add column source_rule_project text;
alter table public.message_block_state add column source_rule_project text;
alter table public.message_blocks add column source_rule_project text;
alter table public.message_deliveries add column source_rule_project text;
alter table public.message_send_request_keys add column source_rule_project text;
alter table public.user_agent_thread_dismissed add column source_rule_project text;
alter table public.post_body_history add column source_rule_project text;
alter table public.kept_delivery_expiries add column source_rule_project text;
alter table public.embedding_window_states add column source_rule_project text;
alter table public.search_term_queue add column source_rule_project text;
alter table public.events add column source_rule_project text;
alter table public.event_write_ids add column source_rule_project text;
alter table public.outbox_role_copy_expiries add column source_rule_project text;
alter table public.outbox_role_undelivered_notes add column source_rule_project text;
alter table public.project_access_changes add column source_rule_project text;
alter table public.refs add column from_source_rule_project text, add column to_source_rule_project text;
alter table public.graph_tuples add column from_source_rule_project text, add column to_source_rule_project text;
alter table public.refs add column to_check_rule_project text;
alter table public.graph_nodes add column source_rule_project text;
