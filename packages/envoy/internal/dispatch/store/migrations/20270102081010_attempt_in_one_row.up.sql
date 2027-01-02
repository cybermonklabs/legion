-- 20270102081010_attempt_in_one_row.up.sql
--
-- Gives an attempt to deliver a post its place in the queue: the columns send_* of comment_deliveries hold what delivery_intents
-- holds of the same attempt, and send_ended_envelopes the ends of kept copies that kept_delivery_expiries holds. The triggers keep
-- the two sides the same while the build before serves beside this release, and after a rollback to it. The functions stand
-- in 20270102081000, which says what each one passes on.
--
-- send_key is the key of the sending, and an attempt without one has none: an older attempt, or one between the two statements
-- that store it. send_outcome is how the sending ended, and no value means that it waits.
--
-- One statement locks the three tables, in the mode that a new column and "drop trigger" need. It waits for nobody: where
-- a table is in use it fails, and the runner tries the file again. Each new column is empty, so no row is written again.
-- The checks are "not valid": they hold for each write from now on, and read no stored row under the lock.
--
-- comment_deliveries_watermark names its columns now. It marks the list of comments as changed, and no list shows the sending, so
-- a try of the sender marks nothing. A column that a list shows later needs its name there.
--
-- name_recipient_of_older_reply wrote the row of the queue itself. It gives the attempt its key instead, and the trigger
-- makes the row.
set local lock_timeout = '500ms';
lock table public.comment_deliveries, public.delivery_intents, public.kept_delivery_expiries in access exclusive mode nowait;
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

create trigger delivery_intents_to_attempt
  after insert or delete or update of event_id, event_owner, event_seq, dedupe_id, state, attempt_count, next_attempt_at,
    first_tried_at, last_error, created_at, settled_at, receipt_event_id, holder_at_send, holder_epoch_at_send
  on public.delivery_intents for each row execute function public.delivery_intents_to_attempt();
create trigger attempt_to_delivery_intents
  after insert or update of claimed_at, send_event_id, send_event_owner, send_event_seq, send_key, send_queued_at, send_tries,
    send_first_tried_at, send_next_try_at, send_last_error, send_holder, send_holder_epoch, send_ended_at, send_outcome,
    send_receipt_event_id
  on public.comment_deliveries for each row when (new.send_key is not null)
  execute function public.attempt_to_delivery_intents();
create trigger kept_delivery_expiry_to_attempts
  after insert or update of forward_unconfirmed
  on public.kept_delivery_expiries for each row execute function public.kept_delivery_expiry_to_attempts();
create trigger attempt_to_kept_delivery_expiries
  after insert or update of send_ended_envelopes
  on public.comment_deliveries for each row when (new.send_ended_envelopes is not null)
  execute function public.attempt_to_kept_delivery_expiries();
create trigger delivery_attempt_notify
  after insert or update of send_key
  on public.comment_deliveries for each row when (new.send_key is not null and new.send_ended_at is null)
  execute function public.delivery_attempt_notify();

drop trigger comment_deliveries_watermark on public.comment_deliveries;
create constraint trigger comment_deliveries_watermark
  after insert or delete or update of comment_id, target, attempt, delivery, session_id, envelope_id, state, error, resolve_error,
    reply_id, created_at, claimed_at, duplicate, requested_by, project_key, target_project_keys, target_owner_required,
    target_parties, copied_project_keys, copied_owner_required, copied_parties, error_author, accepted_at, accepted_as, urgency,
    connected_only, withdrawn_at, command_outcome, command_outcome_at, queues_unknown_session, owner, parties, deferred_by,
    kept_expiry_envelope_id
  on public.comment_deliveries deferrable initially deferred for each row
  execute function public.comment_side_table_watermark();
alter table public.comment_deliveries enable always trigger comment_deliveries_watermark;

create or replace function public.name_recipient_of_older_reply() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_comment public.comments;
  v_head uuid;
  v_target text;
  v_session text;
  v_mode text;
begin
  select c.* into v_comment from public.comments c
  where c.id = (new.payload ->> 'id')::uuid and c.issue_key = new.issue_key and c.ask_id is null and c.anchor is null;
  select coalesce(p.reply_to, p.id) into v_head from public.comments p where p.id = v_comment.reply_to;
  select min(sent.target) into v_target
  from public.comment_deliveries sent join public.comments first on first.id = sent.comment_id
  where first.id = v_head and first.ask_id is null and sent.queues_unknown_session
  having count(distinct sent.target) = 1;
  if v_target is null
    or exists (select from public.comment_mentions m where m.comment_id = v_comment.id and m.target = v_target) then
    return new;
  end if;
  v_session := case when v_target like 'session:%' then substring(v_target from 9) end;
  v_mode := coalesce((select min(m.delivery) from public.comment_mentions m where m.comment_id = v_comment.id), (
    select d.delivery from public.comment_deliveries d join public.comments t on t.id = d.comment_id
    where (t.id = v_head or t.reply_to = v_head) and (d.target = v_target or 'session:' || d.session_id = v_target)
    order by d.created_at desc, t.created_at desc, t.id desc, d.target desc, d.attempt desc limit 1), 'steer');

  insert into public.comment_mentions (comment_id, target, delivery, resolved_session_id)
  values (v_comment.id, v_target, v_mode, v_session);
  insert into public.comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at, requested_by,
                                         queues_unknown_session, created_at, send_event_id, send_event_owner, send_event_seq,
                                         send_key, send_queued_at, send_tries)
  values (v_comment.id, v_target, 1, v_mode, 'pending', now(), v_comment.author, true, v_comment.created_at,
          new.id, 'issue:' || new.issue_key, new.seq, v_comment.id || ':' || v_target || ':' || v_mode, now(), 0);
  new.payload := pg_catalog.jsonb_set(new.payload, '{mentions}',
    coalesce(nullif(new.payload -> 'mentions', 'null'), '[]') || pg_catalog.jsonb_build_array(
      pg_catalog.jsonb_build_object('target', v_target, 'delivery', v_mode, 'session_id', v_session)));
  return new;
end;
$$;
revoke execute on function public.name_recipient_of_older_reply() from public;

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
