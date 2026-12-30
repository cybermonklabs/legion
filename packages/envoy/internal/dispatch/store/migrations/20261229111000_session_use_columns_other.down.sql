set local lock_timeout = '500ms';
lock table "public"."answer_agreements",
  "public"."artifact_version_counts",
  "public"."ask_block_state",
  "public"."ask_rewrites",
  "public"."comment_fallback_copies",
  "public"."comment_list_marks",
  "public"."comment_mentions",
  "public"."comment_thread_follows",
  "public"."comment_watermarks",
  "public"."decision_keeps",
  "public"."definitions",
  "public"."doc_ask_block_authors",
  "public"."doc_conditional_edit_queue",
  "public"."doc_guarded_ranges",
  "public"."doc_refused_clients",
  "public"."doc_retired_clients",
  "public"."doc_snapshots",
  "public"."document_edit_notices",
  "public"."file_text",
  "public"."push_waits",
  "public"."session_titles",
  "public"."user_ask_snooze",
  "public"."user_document_reads"
  in access exclusive mode nowait;
alter table "public"."answer_agreements" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."artifact_version_counts" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."ask_block_state" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."ask_rewrites" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."comment_fallback_copies" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."comment_list_marks" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."comment_mentions" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."comment_thread_follows" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."comment_watermarks" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."decision_keeps" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."definitions" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."doc_ask_block_authors" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."doc_conditional_edit_queue" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."doc_guarded_ranges" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."doc_refused_clients" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."doc_retired_clients" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."doc_snapshots" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."document_edit_notices" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."file_text" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."push_waits" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."session_titles" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."user_ask_snooze" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."user_document_reads" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
