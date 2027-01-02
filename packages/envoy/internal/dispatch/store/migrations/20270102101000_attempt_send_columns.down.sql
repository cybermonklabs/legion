-- 20270102101000_attempt_send_columns.down.sql
--
-- The way back behind this release is the image alone: the build before does not know the columns. Run this file only to take the
-- schema back, and only once no process of a release with these columns serves: a read at a past time of such a release names
-- them, and fails without them.
--
-- Four of the five indexes go with the columns: comment_deliveries_send_due, comment_deliveries_send_event,
-- comment_deliveries_send_key and comment_deliveries_send_target. So their version rows go too, and the next deploy owes them
-- again. Until then, or until their rows in index_build_declarations are deleted, an older build reports each of the four as
-- overdue, and an alert selects that line. comment_deliveries_queued_no_session (20270102101040) uses none of the columns and stays.
set local lock_timeout = '500ms';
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
delete from public.schema_migrations where version in (20270102101000, 20270102101010, 20270102101020, 20270102101030, 20270102101050);
