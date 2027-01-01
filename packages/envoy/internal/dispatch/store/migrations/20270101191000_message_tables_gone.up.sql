-- 20270101191000_message_tables_gone.up.sql: drops the tables of messages, each function that only they used, and each column that
-- names a message, where no server has ever used the database and no message is stored.
--
-- On every other database it changes nothing. There the server drops the same, by the same text, once it has found each message in
-- its comment and no process of an older build runs (store/messagedrop). A migration runs while servers of the build before still
-- serve, so it can know neither.
--
-- The release that brings 20270101190000_messages_left stopped using these tables and columns: no rule, no function and no
-- statement of a server reads or writes them from then on.
--
-- It is one do block because every statement hangs on what the database holds, so a linter that reads statements (Squawk) sees
-- none of them. The text of the block is that of free.sql, drop.sql and validate.sql in store/messagedrop, and a test holds the two
-- equal (TestANewDatabaseHasTheSchemaThatTheStepLeaves).
--
-- Where it changes nothing it stops no reader and no writer: the runner takes SHARE UPDATE EXCLUSIVE on the tables that the text
-- names, and gives it back with the transaction. A database that it changes has no server that could wait.
--
-- No .down.sql: the tables that it drops are empty.
set local lock_timeout = '500ms';

do $gone$
declare
  statement text;
begin
  if exists (select from public.server_build_announcements) or exists (select from public.messages) then
    return;
  end if;
  lock table public.comment_deliveries, public.events, public.search_items in share update exclusive mode;
  for statement in
-- One statement for each trigger and each foreign key that ties a table which stays to a message table. Each statement runs in a
-- transaction of its own, and takes one table that a request uses. What is gone already gives no row, and then locks no table.
select 'drop trigger ' || t.tgname || ' on public.' || c.relname
from pg_catalog.pg_trigger t join pg_catalog.pg_class c on c.oid = t.tgrelid
where c.relnamespace = 'public'::regnamespace and not t.tgisinternal and (c.relname, t.tgname) in (
  ('comments', 'delete_message_of_comment'),
  ('comment_deliveries', 'write_message_attempt_of_comment'),
  ('post_body_history', 'write_comment_history_of_message'),
  ('item_person_mentions', 'write_comment_person_of_message'),
  ('going_request_posts', 'write_comment_source_of_message'),
  ('ask_rewrites', 'name_question_comment_of_message'),
  ('search_items', 'search_items_no_message'),
  ('events', 'name_recipient_of_older_reply'))
union all
select 'alter table public.' || c.relname || ' drop constraint ' || k.conname
from pg_catalog.pg_constraint k join pg_catalog.pg_class c on c.oid = k.conrelid
where c.relnamespace = 'public'::regnamespace and k.contype = 'f' and (c.relname, k.conname) in (
  ('messages', 'messages_issue_key_fkey'),
  ('messages', 'messages_broadcast_id_fkey'),
  ('post_body_history', 'post_body_history_message_id_fkey'),
  ('item_person_mentions', 'item_person_mentions_message_id_fkey'),
  ('comment_block_texts_owed', 'comment_block_texts_owed_comment_id_fkey'))
  loop
    execute statement;
  end loop;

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

  for statement in
-- One statement for each check that drop.sql made without a look at the rows that stand. What has been looked at gives no row.
select 'alter table public.' || c.relname || ' validate constraint ' || k.conname
from pg_catalog.pg_constraint k join pg_catalog.pg_class c on c.oid = k.conrelid
where c.relnamespace = 'public'::regnamespace and not k.convalidated and (c.relname, k.conname) in (
  ('post_body_history', 'post_body_history_one_owner'),
  ('item_person_mentions', 'item_person_mentions_check'),
  ('going_request_posts', 'going_request_posts_one_post'),
  ('outbox_role_undelivered_notes', 'outbox_role_undelivered_notes_posted_check'))
  loop
    execute statement;
  end loop;
end
$gone$;
