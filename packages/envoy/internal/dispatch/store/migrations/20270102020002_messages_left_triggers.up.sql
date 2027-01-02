-- 20270102020002_messages_left_triggers.up.sql: the triggers that give a row its keys no longer name what only the read of
-- a message needed. While a trigger names message_id, the column cannot be dropped.
-- The tables are locked at once or not at all, against writes alone. No row is read or written.
set local lock_timeout = '500ms';
lock table "public"."comment_deliveries",
  "public"."comments",
  "public"."going_request_posts",
  "public"."item_person_mentions",
  "public"."post_body_history"
  in share row exclusive mode nowait;
create or replace trigger zz_row_security_stamp before insert or update of "comment_id", "copied_owner_required", "copied_parties", "copied_project_keys", "error", "error_author", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.comment_deliveries for each row execute function public.comment_deliveries_row_security_stamp();
create or replace trigger zz_row_security_stamp_direct before insert or update of "answers", "artifact_id", "author", "body", "copied_owner_required", "copied_parties", "copied_project_keys", "direct_session_id", "issue_key", "moved", "owner", "parties", "project_key", "recipient_decided", "recipient_person", "recipient_project", "replies_to_block", "replies_to_quote", "reply_to", "target_owner_required", "target_parties", "target_project_keys", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.comments for each row when (new.direct_session_id is not null and new.issue_key is null and new.artifact_id is null) execute function public.comments_direct_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "comment_id", "copied_owner_required", "copied_parties", "copied_project_keys", "owner", "parties", "project_key", "request_id", "target_owner_required", "target_parties", "target_project_keys" on public.going_request_posts for each row execute function public.going_request_posts_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "ask_id", "comment_id", "copied_owner_required", "copied_parties", "copied_project_keys", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.item_person_mentions for each row execute function public.item_person_mentions_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "body", "comment_id", "copied_owner_required", "copied_parties", "copied_project_keys", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.post_body_history for each row execute function public.post_body_history_row_security_stamp();
