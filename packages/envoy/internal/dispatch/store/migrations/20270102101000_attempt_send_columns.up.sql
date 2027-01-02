-- 20270102101000_attempt_send_columns.up.sql
--
-- Adds the columns that give an attempt to deliver a post its place in the queue: send_* hold what delivery_intents holds of the
-- same attempt, and send_ended_envelopes the ends of kept copies that kept_delivery_expiries holds. No program writes them yet,
-- and only a read at a past time names them, as it names each column of the table. They and their indexes stand one release before
-- the program that uses them, because its sender reads by these indexes within a time limit, and no release waits for an index of
-- a large table.
--
-- send_key is the key of the sending, and an attempt without one has none. send_outcome is how the sending ended, and no value
-- means that it waits.
--
-- The file locks one table and waits at most 500 ms for it, since each later request for the table queues behind that wait. Then
-- the runner tries again. Each new column is empty, so no row is written again. The checks are "not valid": they hold for each
-- write from now on, and read no stored row under the lock.
set local lock_timeout = '500ms';
alter table public.comment_deliveries
  add column send_event_id bigint,
  add column send_event_owner text,
  add column send_event_seq bigint,
  add column send_key text,
  add column send_queued_at timestamptz,
  add column send_tries bigint,
  add column send_first_tried_at timestamptz,
  add column send_next_try_at timestamptz,
  add column send_last_error text,
  add column send_holder text,
  add column send_holder_epoch bigint,
  add column send_ended_at timestamptz,
  add column send_outcome text,
  add column send_receipt_event_id bigint,
  add column send_ended_envelopes jsonb,
  add constraint comment_deliveries_send_outcome_check
    check (send_outcome in ('sent', 'queued', 'kept', 'failed', 'refused')) not valid,
  add constraint comment_deliveries_send_ended_check
    check ((send_ended_at is null) = (send_outcome is null)) not valid,
  add constraint comment_deliveries_send_key_check
    check (case when send_key is null
      then num_nonnulls(send_event_id, send_event_owner, send_event_seq, send_queued_at, send_tries, send_first_tried_at,
                        send_next_try_at, send_last_error, send_holder, send_holder_epoch, send_ended_at, send_receipt_event_id) = 0
      else num_nulls(send_queued_at, send_tries) = 0 end) not valid,
  add constraint comment_deliveries_send_ended_envelopes_check
    check (jsonb_typeof(send_ended_envelopes) = 'object') not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (send_event_id, send_event_owner, send_event_seq, send_key, send_queued_at, send_tries, send_first_tried_at,
        send_next_try_at, send_last_error, send_holder, send_holder_epoch, send_ended_at, send_outcome, send_receipt_event_id,
        send_ended_envelopes)
      on public.comment_deliveries to dispatch_reader;
  end if;
end
$$;
