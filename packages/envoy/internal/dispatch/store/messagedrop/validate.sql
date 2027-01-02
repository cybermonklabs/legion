-- One statement for each check that drop.sql made without a look at the rows that stand. What has been looked at gives no row.
select 'alter table public.' || c.relname || ' validate constraint ' || k.conname
from pg_catalog.pg_constraint k join pg_catalog.pg_class c on c.oid = k.conrelid
where c.relnamespace = 'public'::regnamespace and not k.convalidated and (c.relname, k.conname) in (
  ('post_body_history', 'post_body_history_one_owner'),
  ('item_person_mentions', 'item_person_mentions_check'),
  ('going_request_posts', 'going_request_posts_one_post'),
  ('outbox_role_undelivered_notes', 'outbox_role_undelivered_notes_posted_check'))
