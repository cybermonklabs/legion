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
