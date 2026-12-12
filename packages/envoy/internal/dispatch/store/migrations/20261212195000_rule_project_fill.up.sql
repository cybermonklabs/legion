-- 20261212195000_rule_project_fill.up.sql — the fill's record of how far it has come, and the
-- markers of this change's own copy-only updates.
--
-- This change copies onto each row of the class the project its row-security rule reads (later
-- migrations add the columns, their lookups and their triggers). store.FillRuleProjects sets every
-- row that a trigger did not, in bounded batches, and records in rule_project_fill, one row for each
-- table of the class that holds a copy, how far it has come (plan section 6, "Progress"):
--
--   - cursor, the last key the walk examined, which can be a private issue's (issue_links' primary
--     key is (issue_key, kind, target_key)); examined and written, its counts; done_at, when the
--     table's walk ended;
--   - filling_xact, the id of the batch's own transaction, which each batch writes into its row
--     before its first write of a content row, so a cascade trigger of this change that finds its
--     own transaction there returns at once and the fill's writes cascade to nothing;
--   - generation, the mark's generation (rule_project_earlier_mark, migration (0c)) at the start of
--     the pass that walks the table, which the pass's end and the watcher compare with the mark's;
--   - pass, the pass at each start of Dispatch that the row's walk belongs to, the first pass 0, so
--     an interrupted pass resumes where it was, and ended_at, when that pass ended.
--
-- Only added copies are walked. Native project labels stay under their base writers; the
-- graph-node entries hold only the additional message and result conditions.
--
-- rule_project_own_updates (section 7) holds, for each copy-only update one of this change's
-- trigger functions makes of a row that a marker check reads, the transaction, the table and the
-- row's key, written in a statement of its own before the update, so a base trigger function that
-- section 7 guards tells this change's copy-only update from any other write; the pass at each
-- start deletes the rows of transactions that are no longer in progress.
--
-- Both tables are the owner's alone. #6138's role migration grants dispatch_app every right on each
-- table a later migration makes (its default privileges), so each gets row security and the
-- owner-only policy viewer, which passes every role but the request role: dispatch_app reads and
-- writes no row of either, and the owner, which bypasses row security that is not forced, fills
-- them. store.RowSecurityClasses classes both as RowSecurityOwnerOnly (OW). No GRANT or REVOKE: the
-- census reads neither, and either would take the size exemption from every later pending migration
-- (plan P10).
--
-- Locks: each create table makes a new table, and the inserts write that table alone, so no table
-- of the release before is locked or read. Rollback is an image rollback: the release before names
-- neither table.

create table public.rule_project_fill (
	table_name text primary key,
	cursor jsonb not null default '{}',
	examined bigint not null default 0,
	written bigint not null default 0,
	done_at timestamptz,
	filling_xact xid8,
	generation bigint,
	pass bigint not null default 0,
	ended_at timestamptz
);

alter table public.rule_project_fill enable row level security;
create policy viewer on public.rule_project_fill for all to public
	using ((select not dispatch_request_role()))
	with check ((select not dispatch_request_role()));

insert into public.rule_project_fill (table_name) values
	('artifact_reviews'),
	('artifact_versions'),
	('artifacts'),
	('ask_block_refs'),
	('ask_block_state'),
	('ask_block_texts'),
	('ask_blocks'),
	('ask_followers'),
	('asks'),
	('block_refs'),
	('check_result_retractions'),
	('check_results'),
	('comment_block_refs'),
	('comment_block_state'),
	('comment_block_texts'),
	('comment_blocks'),
	('comment_deliveries'),
	('comment_fallback_copies'),
	('comment_mentions'),
	('comment_thread_follows'),
	('comment_watermarks'),
	('comments'),
	('decision_keeps'),
	('delivery_pull_requests'),
	('design_gates'),
	('doc_ask_block_authors'),
	('doc_checkpoints'),
	('doc_closed_edit_sources'),
	('doc_conditional_edit_queue'),
	('doc_pending_authors'),
	('doc_retired_clients'),
	('doc_snapshots'),
	('doc_updates'),
	('document_block_texts'),
	('document_block_versions'),
	('document_blocks'),
	('document_edit_notices'),
	('document_indexed_versions'),
	('document_search'),
	('embedding_issue_sources'),
	('embedding_window_states'),
	('events'),
	('going_events'),
	('going_request_posts'),
	('graph_tuples'),
	('handoffs'),
	('issue_components'),
	('issue_external_links'),
	('issue_links'),
	('issue_role_holders'),
	('issue_sessions'),
	('message_block_refs'),
	('message_block_state'),
	('message_blocks'),
	('message_deliveries'),
	('messages'),
	('outbox_role_copy_expiries'),
	('outbox_role_undelivered_notes'),
	('post_body_history'),
	('priority_tuples'),
	('project_access_changes'),
	('pull_request_attribution_moves'),
	('pull_request_heads'),
	('pull_request_reads_owed'),
	('pull_request_texts'),
	('reference_excerpt_freshness'),
	('reference_excerpt_owed'),
	('refs'),
	('search_coverage_issues'),
	('search_term_queue'),
	('user_agent_thread_dismissed'),
	('user_ask_snooze'),
	('user_document_reads'),
	('user_issue_state'),
	('workflow_nodes'),
	('workflow_tuples'),
	('write_suggestions');

insert into public.rule_project_fill (table_name) values
	('artifact_retirements'), ('ask_rewrites'), ('definitions'), ('event_write_ids'),
	('graph_nodes'), ('issue_role_session_holders'), ('kept_delivery_expiries'),
	('message_send_request_keys'), ('question_document_revisions'),
	('question_owner_revisions'), ('question_version_revisions'), ('search_text_versions_spec');

create table public.rule_project_own_updates (
	xact xid8 not null,
	table_name text not null,
	row_key text not null
);

-- JSON encodings of legal source identities can exceed a B-tree entry. Hash equality keeps those
-- identities intact; marker reads still compare the full transaction, table and row key.
create index rule_project_own_updates_identity on public.rule_project_own_updates using hash (row_key);

alter table public.rule_project_own_updates enable row level security;
create policy viewer on public.rule_project_own_updates for all to public
	using ((select not dispatch_request_role()))
	with check ((select not dispatch_request_role()));
