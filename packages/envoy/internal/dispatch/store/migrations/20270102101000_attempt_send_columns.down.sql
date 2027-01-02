-- 20270102101000_attempt_send_columns.down.sql
--
-- Rolling back past this release is an image rollback alone: no program uses the columns. Run this only to take the schema back.
-- The indexes of 20270102101010 to 20270102101050 go with the columns, so their versions go too, and the next upgrade builds them again.
set local lock_timeout = '500ms';
lock table public.comment_deliveries in access exclusive mode nowait;
alter table public.comment_deliveries
  drop column send_event_id,
  drop column send_event_owner,
  drop column send_event_seq,
  drop column send_key,
  drop column send_queued_at,
  drop column send_tries,
  drop column send_first_tried_at,
  drop column send_next_try_at,
  drop column send_last_error,
  drop column send_holder,
  drop column send_holder_epoch,
  drop column send_ended_at,
  drop column send_outcome,
  drop column send_receipt_event_id,
  drop column send_ended_envelopes;
delete from public.schema_migrations where version in (20270102101010, 20270102101020, 20270102101030, 20270102101040, 20270102101050);
