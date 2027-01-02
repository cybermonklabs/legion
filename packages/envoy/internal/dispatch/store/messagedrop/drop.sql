alter table public.post_body_history
  drop constraint post_body_history_one_owner,
  drop column message_id,
  add constraint post_body_history_one_owner check (comment_id is not null) not valid;
alter table public.item_person_mentions
  drop constraint item_person_mentions_check,
  drop column message_id,
  add constraint item_person_mentions_check check (num_nonnulls(comment_id, ask_id) = 1) not valid;
alter table public.going_request_posts
  drop constraint going_request_posts_one_post,
  drop column message_id,
  add constraint going_request_posts_one_post check (comment_id is not null) not valid;
alter table public.outbox_role_undelivered_notes
  drop constraint outbox_role_undelivered_notes_posted_check,
  drop column message_id,
  add constraint outbox_role_undelivered_notes_posted_check check ((posted_at is null) = (comment_id is null)) not valid;
alter table public.ask_rewrites drop column question_message;
drop trigger if exists key_fill_waits_for_message_tables on public.key_fill_control;
drop function if exists public.key_fill_waits_for_message_tables();

drop table public.message_block_refs, public.message_blocks, public.message_block_state, public.message_send_request_keys,
  public.user_agent_thread_dismissed, public.message_deliveries, public.messages, public.comment_block_texts_owed;

drop function public.message_block_state_row_security_stamp(), public.message_blocks_row_security_stamp(),
  public.message_deliveries_row_security_stamp(), public.message_send_request_keys_row_security_stamp(),
  public.messages_row_security_stamp(), public.messages_row_security_propagate(), public.user_agent_thread_dismissed_row_security_stamp(),
  public.backlink_mark_message_blocks(), public.backlink_mark_message_block_refs(),
  public.refs_decisions_forms_owe_inserted_message_block_refs(), public.refs_forms_owe_deleted_message_block_refs(),
  public.messages_search(), public.messages_search_items_queue(), public.messages_search_term_queue(), public.messages_scope_marks(),
  public.user_threads_message(), public.user_agent_thread_dismissed_clear(),
  public.dispatch_message_search_keys(tsquery, text, integer),
  public.message_bridge_enter(), public.message_thread_head(uuid), public.message_thread_session(uuid),
  public.message_retry_mention_added(uuid, timestamptz), public.message_comments_make(uuid[]),
  public.message_comment_delete(uuid, timestamptz, jsonb), public.comment_message_delete(uuid, timestamptz, jsonb),
  public.write_comment_of_message(), public.write_comment_history_of_message(), public.write_comment_person_of_message(),
  public.write_comment_attempt_of_message(), public.write_message_attempt_of_comment(), public.delete_message_of_comment(),
  public.write_comment_dismissal_of_message(), public.write_comment_send_key_of_message(), public.write_comment_source_of_message(),
  public.name_question_comment_of_message(), public.search_items_no_message(), public.name_recipient_of_older_reply();
