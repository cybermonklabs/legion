-- A row of these tables stores its project and, where it has them, its owner, the people it is meant for, who may read
-- the items that it names or whose words it copies, and who wrote it. The columns have no default: an earlier build
-- writes without them.
set local lock_timeout = '500ms';
lock table "public"."agent_sessions",
  "public"."answer_agreements",
  "public"."artifact_version_counts",
  "public"."ask_block_state",
  "public"."ask_rewrites",
  "public"."broadcasts",
  "public"."check_result_retractions",
  "public"."check_results",
  "public"."comment_deliveries",
  "public"."comment_fallback_copies",
  "public"."comment_list_marks",
  "public"."comment_mentions",
  "public"."comment_thread_follows",
  "public"."comment_watermarks",
  "public"."decision_keeps",
  "public"."definitions",
  "public"."delivery_intents",
  "public"."design_gate_changes",
  "public"."design_gate_publications",
  "public"."doc_ask_block_authors",
  "public"."doc_conditional_edit_queue",
  "public"."doc_guarded_ranges",
  "public"."doc_refused_clients",
  "public"."doc_retired_clients",
  "public"."doc_snapshots",
  "public"."document_edit_notices",
  "public"."embedding_issue_sources",
  "public"."event_write_ids",
  "public"."file_text",
  "public"."going_events",
  "public"."going_plan_landings",
  "public"."going_plan_rows",
  "public"."going_plans",
  "public"."going_request_posts",
  "public"."going_request_sources",
  "public"."going_requests",
  "public"."going_run_events",
  "public"."going_run_steps",
  "public"."going_runs",
  "public"."handoffs",
  "public"."issue_facts",
  "public"."issue_filings",
  "public"."issue_role_holders",
  "public"."issue_role_session_holders",
  "public"."issue_sessions",
  "public"."issue_task_progress_rules",
  "public"."item_person_mentions",
  "public"."kept_delivery_expiries",
  "public"."message_block_state",
  "public"."message_deliveries",
  "public"."message_send_request_keys",
  "public"."outbox_role_copy_expiries",
  "public"."post_body_history",
  "public"."project_access_changes",
  "public"."push_waits",
  "public"."request_key_steps",
  "public"."request_keys",
  "public"."route_roster",
  "public"."search_coverage_issues",
  "public"."search_text_versions",
  "public"."search_text_versions_spec",
  "public"."session_owners",
  "public"."session_titles",
  "public"."user_agent_pin",
  "public"."user_agent_read",
  "public"."user_agent_reply_read",
  "public"."user_agent_state",
  "public"."user_agent_thread_dismissed",
  "public"."user_ask_snooze",
  "public"."user_document_reads",
  "public"."user_issue_state",
  "public"."user_threads",
  "public"."word_questions"
  in access exclusive mode nowait;
alter table "public"."agent_sessions" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."answer_agreements" add column if not exists "project_key" text;
alter table "public"."artifact_version_counts" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."ask_block_state" add column if not exists "project_key" text;
alter table "public"."ask_rewrites" add column if not exists "project_key" text;
alter table "public"."broadcasts" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[], add column if not exists "writer_project" text, add column if not exists "writer_person" text, add column if not exists "writer_recorded" boolean, add column if not exists "writer_decides" boolean, add column if not exists "writer_project_known" boolean, add column if not exists "writer_origin" text, add column if not exists "recipient_project" text;
alter table "public"."check_result_retractions" add column if not exists "project_key" text, add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."check_results" add column if not exists "project_key" text, add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."comment_deliveries" add column if not exists "project_key" text, add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table public.comment_deliveries add column error_author jsonb;
alter table "public"."comment_fallback_copies" add column if not exists "project_key" text;
alter table "public"."comment_list_marks" add column if not exists "project_key" text;
alter table "public"."comment_mentions" add column if not exists "project_key" text;
alter table "public"."comment_thread_follows" add column if not exists "project_key" text;
alter table "public"."comment_watermarks" add column if not exists "project_key" text;
alter table "public"."decision_keeps" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "writer_project" text, add column if not exists "writer_person" text, add column if not exists "writer_recorded" boolean, add column if not exists "writer_decides" boolean, add column if not exists "writer_project_known" boolean, add column if not exists "writer_origin" text, add column if not exists "recipient_project" text;
alter table "public"."definitions" add column if not exists "subject_project" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "writer_project" text, add column if not exists "writer_person" text, add column if not exists "writer_recorded" boolean, add column if not exists "writer_decides" boolean, add column if not exists "writer_project_known" boolean, add column if not exists "writer_origin" text, add column if not exists "recipient_project" text;
alter table "public"."delivery_intents" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."design_gate_changes" add column if not exists "project_key" text;
alter table "public"."design_gate_publications" add column if not exists "project_key" text;
alter table "public"."doc_ask_block_authors" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."doc_conditional_edit_queue" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."doc_guarded_ranges" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."doc_refused_clients" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."doc_retired_clients" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."doc_snapshots" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."document_edit_notices" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."embedding_issue_sources" add column if not exists "project_key" text;
alter table "public"."event_write_ids" add column if not exists "project_key" text;
alter table "public"."file_text" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."going_events" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."going_plan_landings" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."going_plan_rows" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."going_plans" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."going_request_posts" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."going_request_sources" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."going_requests" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[], add column if not exists "writer_project" text, add column if not exists "writer_person" text, add column if not exists "writer_recorded" boolean, add column if not exists "writer_decides" boolean, add column if not exists "writer_project_known" boolean, add column if not exists "writer_origin" text, add column if not exists "recipient_project" text;
alter table "public"."going_run_events" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."going_run_steps" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."going_runs" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[], add column if not exists "writer_project" text, add column if not exists "writer_person" text, add column if not exists "writer_recorded" boolean, add column if not exists "writer_decides" boolean, add column if not exists "writer_project_known" boolean, add column if not exists "writer_origin" text, add column if not exists "recipient_project" text;
alter table "public"."handoffs" add column if not exists "project_key" text;
alter table "public"."issue_facts" add column if not exists "project_key" text, add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."issue_filings" add column if not exists "project_key" text, add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."issue_role_holders" add column if not exists "project_key" text;
alter table "public"."issue_role_session_holders" add column if not exists "project_key" text;
alter table "public"."issue_sessions" add column if not exists "project_key" text;
alter table "public"."issue_task_progress_rules" add column if not exists "project_key" text;
alter table "public"."item_person_mentions" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."kept_delivery_expiries" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."message_block_state" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."message_deliveries" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table public.message_deliveries add column error_author jsonb;
alter table "public"."message_send_request_keys" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."outbox_role_copy_expiries" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."post_body_history" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."project_access_changes" add column if not exists "project_key" text;
alter table "public"."push_waits" add column if not exists "project_key" text;
alter table "public"."request_key_steps" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."request_keys" add column if not exists "subject_project" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table public.request_keys add column source_relation text;
alter table public.request_keys add column source_id text;
alter table "public"."route_roster" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."search_coverage_issues" add column if not exists "project_key" text;
alter table "public"."search_text_versions" add column if not exists "subject_project" text, add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."search_text_versions_spec" add column if not exists "project_key" text;
alter table "public"."session_owners" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."session_titles" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "writer_project" text, add column if not exists "writer_person" text, add column if not exists "writer_recorded" boolean, add column if not exists "writer_decides" boolean, add column if not exists "writer_project_known" boolean, add column if not exists "writer_origin" text, add column if not exists "recipient_project" text;
alter table public.session_titles add column writer_actor jsonb;
alter table "public"."user_agent_pin" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."user_agent_read" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."user_agent_reply_read" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."user_agent_state" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."user_agent_thread_dismissed" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."user_ask_snooze" add column if not exists "project_key" text;
alter table "public"."user_document_reads" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "writer_project" text, add column if not exists "writer_person" text, add column if not exists "writer_recorded" boolean, add column if not exists "writer_decides" boolean, add column if not exists "writer_project_known" boolean, add column if not exists "writer_origin" text, add column if not exists "recipient_project" text;
alter table "public"."user_issue_state" add column if not exists "project_key" text;
alter table "public"."user_threads" add column if not exists "subject_project" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."word_questions" add column if not exists "subject_project" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key", "owner", "parties") on "public"."agent_sessions" to dispatch_reader;
    grant select ("project_key") on "public"."answer_agreements" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."artifact_version_counts" to dispatch_reader;
    grant select ("project_key") on "public"."ask_block_state" to dispatch_reader;
    grant select ("project_key") on "public"."ask_rewrites" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project") on "public"."broadcasts" to dispatch_reader;
    grant select ("project_key", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."check_result_retractions" to dispatch_reader;
    grant select ("project_key", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."check_results" to dispatch_reader;
    grant select ("project_key", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties", "error_author") on "public"."comment_deliveries" to dispatch_reader;
    grant select ("project_key") on "public"."comment_fallback_copies" to dispatch_reader;
    grant select ("project_key") on "public"."comment_list_marks" to dispatch_reader;
    grant select ("project_key") on "public"."comment_mentions" to dispatch_reader;
    grant select ("project_key") on "public"."comment_thread_follows" to dispatch_reader;
    grant select ("project_key") on "public"."comment_watermarks" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project") on "public"."decision_keeps" to dispatch_reader;
    grant select ("subject_project", "owner", "parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project") on "public"."definitions" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."delivery_intents" to dispatch_reader;
    grant select ("project_key") on "public"."design_gate_changes" to dispatch_reader;
    grant select ("project_key") on "public"."design_gate_publications" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."doc_ask_block_authors" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."doc_conditional_edit_queue" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."doc_guarded_ranges" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."doc_refused_clients" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."doc_retired_clients" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."doc_snapshots" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."document_edit_notices" to dispatch_reader;
    grant select ("project_key") on "public"."embedding_issue_sources" to dispatch_reader;
    grant select ("project_key") on "public"."event_write_ids" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."file_text" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."going_events" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."going_plan_landings" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."going_plan_rows" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."going_plans" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."going_request_posts" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."going_request_sources" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project") on "public"."going_requests" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."going_run_events" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."going_run_steps" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project") on "public"."going_runs" to dispatch_reader;
    grant select ("project_key") on "public"."handoffs" to dispatch_reader;
    grant select ("project_key", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."issue_facts" to dispatch_reader;
    grant select ("project_key", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."issue_filings" to dispatch_reader;
    grant select ("project_key") on "public"."issue_role_holders" to dispatch_reader;
    grant select ("project_key") on "public"."issue_role_session_holders" to dispatch_reader;
    grant select ("project_key") on "public"."issue_sessions" to dispatch_reader;
    grant select ("project_key") on "public"."issue_task_progress_rules" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."item_person_mentions" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."kept_delivery_expiries" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."message_block_state" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties", "error_author") on "public"."message_deliveries" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."message_send_request_keys" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."outbox_role_copy_expiries" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."post_body_history" to dispatch_reader;
    grant select ("project_key") on "public"."project_access_changes" to dispatch_reader;
    grant select ("project_key") on "public"."push_waits" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."request_key_steps" to dispatch_reader;
    grant select ("subject_project", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties", "source_relation", "source_id") on "public"."request_keys" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."route_roster" to dispatch_reader;
    grant select ("project_key") on "public"."search_coverage_issues" to dispatch_reader;
    grant select ("subject_project", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."search_text_versions" to dispatch_reader;
    grant select ("project_key") on "public"."search_text_versions_spec" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."session_owners" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project", "writer_actor") on "public"."session_titles" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."user_agent_pin" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."user_agent_read" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."user_agent_reply_read" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."user_agent_state" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."user_agent_thread_dismissed" to dispatch_reader;
    grant select ("project_key") on "public"."user_ask_snooze" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project") on "public"."user_document_reads" to dispatch_reader;
    grant select ("project_key") on "public"."user_issue_state" to dispatch_reader;
    grant select ("subject_project", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."user_threads" to dispatch_reader;
    grant select ("subject_project", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."word_questions" to dispatch_reader;
  end if;
end
$$;
