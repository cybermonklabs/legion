-- Nullable protection columns precede every content stamper.
set local lock_timeout = '500ms';
lock table "public"."agent_sessions",
  "public"."answer_agreements",
  "public"."architecture_sources",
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
  "public"."component_facts",
  "public"."core_outage_effects",
  "public"."core_outage_items",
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
  "public"."legion_reads",
  "public"."message_block_state",
  "public"."message_deliveries",
  "public"."message_send_request_keys",
  "public"."near_copy_checks",
  "public"."outbox_role_copy_expiries",
  "public"."post_body_history",
  "public"."project_access_changes",
  "public"."project_controllers",
  "public"."project_privacy_acks",
  "public"."project_privacy_preparations",
  "public"."project_rank_orders",
  "public"."project_role_holder_marks",
  "public"."push_waits",
  "public"."related_checks",
  "public"."request_key_steps",
  "public"."request_keys",
  "public"."route_roster",
  "public"."search_coverage_issues",
  "public"."search_text_versions",
  "public"."search_text_versions_spec",
  "public"."session_owners",
  "public"."session_titles",
  "public"."spec_check_results",
  "public"."spec_check_run_reads",
  "public"."spec_sources",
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
alter table "public"."architecture_sources" add column if not exists "project_key" text;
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
alter table "public"."component_facts" add column if not exists "project_key" text;
alter table "public"."core_outage_effects" add column if not exists "project" text;
alter table "public"."core_outage_items" add column if not exists "project" text;
alter table "public"."decision_keeps" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "writer_project" text, add column if not exists "writer_person" text, add column if not exists "writer_recorded" boolean, add column if not exists "writer_decides" boolean, add column if not exists "writer_project_known" boolean, add column if not exists "writer_origin" text, add column if not exists "recipient_project" text;
alter table "public"."definitions" add column if not exists "project" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "writer_project" text, add column if not exists "writer_person" text, add column if not exists "writer_recorded" boolean, add column if not exists "writer_decides" boolean, add column if not exists "writer_project_known" boolean, add column if not exists "writer_origin" text, add column if not exists "recipient_project" text;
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
alter table "public"."legion_reads" add column if not exists "project" text;
alter table "public"."message_block_state" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."message_deliveries" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table public.message_deliveries add column error_author jsonb;
alter table "public"."message_send_request_keys" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."near_copy_checks" add column if not exists "project_key" text;
alter table "public"."outbox_role_copy_expiries" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."post_body_history" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."project_access_changes" add column if not exists "project_key" text;
alter table "public"."project_controllers" add column if not exists "project_key" text;
alter table "public"."project_privacy_acks" add column if not exists "project_key" text;
alter table "public"."project_privacy_preparations" add column if not exists "project_key" text;
alter table "public"."project_rank_orders" add column if not exists "project_key" text;
alter table "public"."project_role_holder_marks" add column if not exists "project_key" text;
alter table "public"."push_waits" add column if not exists "project_key" text;
alter table "public"."related_checks" add column if not exists "project_key" text;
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
alter table "public"."spec_check_results" add column if not exists "project_key" text;
alter table "public"."spec_check_run_reads" add column if not exists "project_key" text;
alter table "public"."spec_sources" add column if not exists "project_key" text;
alter table "public"."user_agent_pin" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."user_agent_read" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."user_agent_reply_read" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."user_agent_state" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
alter table "public"."user_agent_thread_dismissed" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."user_ask_snooze" add column if not exists "project_key" text;
alter table "public"."user_document_reads" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "writer_project" text, add column if not exists "writer_person" text, add column if not exists "writer_recorded" boolean, add column if not exists "writer_decides" boolean, add column if not exists "writer_project_known" boolean, add column if not exists "writer_origin" text, add column if not exists "recipient_project" text;
alter table "public"."user_issue_state" add column if not exists "project_key" text;
alter table "public"."user_threads" add column if not exists "subject_project" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table "public"."word_questions" add column if not exists "project" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
